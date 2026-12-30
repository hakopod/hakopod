package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
	"github.com/hakopod/hakopod/internal/store"
)

// endedActionsVM is an instance Hakopod just terminated, as it reads once the
// cloud has caught up.
func endedActionsVM(i vm.Instance) vm.Instance {
	if i.Charged() {
		i.StoppedAt = time.Now()
	}
	i.State, i.StillCharged = "terminated", false
	return i
}

// observeActionsVMs keeps the usage ledger in step with what the cloud says.
// It only logs a failure: the next sweep repeats it, and counting must never
// stop a job or a cleanup. Standbys, image builders and test launches carry no
// pool and are left out; reason is why a VM that is gone has ended.
func (s *Server) observeActionsVMs(ctx context.Context, c store.ActionsCapacity, at time.Time, list []vm.Instance, reason string) {
	moment := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	seen := []store.ActionsVMObservation{}
	for _, i := range list {
		application, service, ok := strings.Cut(i.Tags[vm.TagPool], "/")
		if state := i.Tags[vm.TagPoolState]; !ok || i.Tags[vm.TagSlot] == "" || state == "standby" || state == "builder" {
			continue
		}
		source := "cold"
		if i.Tags[vm.TagPoolState] == "claimed" {
			source = "standby"
		}
		seen = append(seen, store.ActionsVMObservation{InstanceID: i.ID, SlotID: i.Tags[vm.TagSlot], ApplicationID: application, Service: service,
			Capacity: c.Name, Cloud: c.Cloud, Region: c.Region, Zone: i.Zone, InstanceType: i.Type, Lifecycle: i.Lifecycle, Source: source,
			LaunchedAt: moment(i.LaunchedAt), StoppedAt: moment(i.StoppedAt), Ran: i.Ran, Charged: i.Charged(), Interrupted: i.Interrupted(), FreeSeconds: i.FreeWithin.Seconds(), Reason: reason})
	}
	if err := s.Store.ObserveActionsVMs(ctx, at, seen); err != nil {
		slog.Warn("Actions VM usage could not be recorded", "capacity", c.Name, "error", err.Error())
	}
}

// sweepActionsVMUsage records a complete listing of a capacity: what it shows,
// and the end of VMs it no longer shows.
func (s *Server) sweepActionsVMUsage(ctx context.Context, c store.ActionsCapacity, at time.Time, list []vm.Instance) {
	s.observeActionsVMs(ctx, c, at, list, "finished")
	ids := []string{}
	for _, i := range list {
		ids = append(ids, i.ID)
	}
	if err := s.Store.CloseVanishedActionsVMs(ctx, c.Name, at, ids); err != nil {
		slog.Warn("Actions VM usage could not be closed", "capacity", c.Name, "error", err.Error())
	}
}

// actionsVMPrices remembers prices and failures between passes, so a price is
// not read more often than it changes and a missing permission is not retried
// every minute.
type actionsVMPrices struct {
	entries map[string]*actionsVMPrice
}

type actionsVMPrice struct {
	prices  vm.Prices
	until   time.Time     // when to read again
	backoff time.Duration // grows while reading fails
}

const actionsVMPriceTimeout = 15 * time.Second

// read returns a remembered price, or a new one. ok is false while a failure
// is backed off.
func (c *actionsVMPrices) read(ctx context.Context, now time.Time, key string, keep time.Duration, load func(context.Context) (vm.Prices, error)) (vm.Prices, bool, error) {
	e := c.entries[key]
	if e == nil {
		e = &actionsVMPrice{}
		c.entries[key] = e
	}
	if now.Before(e.until) {
		return e.prices, e.backoff == 0, nil
	}
	step, cancel := context.WithTimeout(ctx, actionsVMPriceTimeout)
	defer cancel()
	v, err := load(step)
	if err != nil {
		e.backoff = min(time.Hour, max(time.Minute, 2*e.backoff))
		e.until = now.Add(e.backoff)
		return vm.Prices{}, false, err
	}
	*e = actionsVMPrice{prices: v, until: now.Add(keep)}
	return v, true, nil
}

// runActionsVMPrices prices the ledger apart from launches, jobs and cleanup,
// which never wait for a price.
func (s *Server) runActionsVMPrices(ctx context.Context) {
	cache := &actionsVMPrices{entries: map[string]*actionsVMPrice{}}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		step, cancel := context.WithTimeout(ctx, 5*time.Minute)
		s.priceActionsVMs(step, cache, time.Now())
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// One worker at a time reads prices; writing one twice would be harmless.
func (s *Server) priceActionsVMs(ctx context.Context, cache *actionsVMPrices, now time.Time) {
	conn, err := s.Store.Pool.Acquire(ctx)
	if err != nil {
		return
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('hakopod.actions.vm_prices',0))").Scan(&locked); err != nil || !locked {
		return
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if _, e := conn.Exec(cleanup, "SELECT pg_advisory_unlock(hashtextextended('hakopod.actions.vm_prices',0))"); e != nil {
			conn.Conn().Close(cleanup)
		}
	}()
	for key, e := range cache.entries {
		if now.Sub(e.until) > time.Hour {
			delete(cache.entries, key)
		}
	}
	if err = errors.Join(s.priceSpotActionsVMs(ctx, cache, now), s.priceOnDemandActionsVMs(ctx, cache, now), s.Store.PruneActionsVMUsage(ctx, now)); err != nil {
		slog.Warn("Actions VM prices could not be updated", "error", err.Error())
	}
}

func (s *Server) priceSpotActionsVMs(ctx context.Context, cache *actionsVMPrices, now time.Time) error {
	pending, err := s.Store.PendingActionsSpotPrices(ctx)
	if err != nil {
		return err
	}
	settings, _, err := s.Store.ActionsCapacitySettings(ctx)
	if err != nil {
		return err
	}
	for _, key := range pending {
		c, ok := settings.Find(key.Capacity)
		if !ok || c.Cloud != key.Cloud || c.Region != key.Region {
			if err = s.Store.SaveActionsPriceError(ctx, key, "spot", "no_capacity"); err != nil {
				return err
			}
			continue
		}
		p := s.actionsVMPricer(ctx, c)
		if p == nil {
			if err = s.Store.SaveActionsPriceError(ctx, key, "spot", "failed"); err != nil {
				return err
			}
			continue
		}
		// A price list names one current price. A price history is read for
		// the time each VM ran, so only its failures are remembered.
		name, keep := strings.Join([]string{"spot", key.Capacity, key.Cloud, key.Region, key.InstanceType, key.Zone}, "/"), time.Duration(0)
		if key.Cloud == "azure" {
			name, keep = strings.Join([]string{"spot", key.Cloud, key.Region, key.InstanceType}, "/"), time.Hour
		}
		prices, ok, err := cache.read(ctx, now, name, keep, func(ctx context.Context) (vm.Prices, error) {
			return p.SpotPrices(ctx, key.InstanceType, key.Zone, key.From, key.To)
		})
		if err != nil {
			slog.Warn("Actions VM spot price could not be read", "capacity", c.Name, "type", key.InstanceType, "error", err.Error())
			if err = s.Store.SaveActionsPriceError(ctx, key, "spot", actionsPriceError(err)); err != nil {
				return err
			}
		}
		if ok {
			if err = s.Store.SaveActionsSpotPrices(ctx, key, prices); err != nil {
				return err
			}
		}
	}
	return nil
}

// priceOnDemandActionsVMs reads list prices, which are the same in every
// account: any capacity of that cloud and region that may read them will do.
func (s *Server) priceOnDemandActionsVMs(ctx context.Context, cache *actionsVMPrices, now time.Time) error {
	pending, err := s.Store.PendingActionsOnDemandPrices(ctx)
	if err != nil {
		return err
	}
	settings, _, err := s.Store.ActionsCapacitySettings(ctx)
	if err != nil {
		return err
	}
	for _, key := range pending {
		failure := "no_capacity"
		for _, c := range settings.Capacities {
			c, _ = settings.Find(c.Name)
			if c.Cloud != key.Cloud || c.Region != key.Region {
				continue
			}
			p := s.actionsVMPricer(ctx, c)
			if p == nil {
				failure = "failed"
				continue
			}
			prices, ok, err := cache.read(ctx, now, strings.Join([]string{"on-demand", c.Name, key.Cloud, key.Region, key.InstanceType}, "/"), 24*time.Hour, func(ctx context.Context) (vm.Prices, error) {
				return p.OnDemandPrice(ctx, key.InstanceType)
			})
			if err != nil {
				slog.Warn("Actions VM on-demand price could not be read", "capacity", c.Name, "type", key.InstanceType, "error", err.Error())
				failure = actionsPriceError(err)
			} else if !ok && failure == "no_capacity" {
				failure = "" // backed off: the VMs it was tried for say why
			}
			if ok {
				if err = s.Store.SaveActionsOnDemandPrice(ctx, key, prices); err != nil {
					return err
				}
				failure = ""
				break
			}
		}
		if failure != "" {
			if err = s.Store.SaveActionsPriceError(ctx, key, "on-demand", failure); err != nil {
				return err
			}
		}
	}
	return nil
}

// actionsPriceError is what the ledger says about a price that was not read.
func actionsPriceError(err error) string {
	switch {
	case errors.Is(err, vm.ErrPriceDenied):
		return "denied"
	case errors.Is(err, vm.ErrNoPrice):
		return "unlisted"
	}
	return "failed"
}

// actionsVMPricer is nil for a cloud whose prices cannot be read.
func (s *Server) actionsVMPricer(ctx context.Context, c store.ActionsCapacity) vm.Pricer {
	provider, err := s.actionsVMProvider(ctx, c)
	if err != nil {
		return nil
	}
	p, _ := provider.(vm.Pricer)
	return p
}

// maxHourlySpendingRange keeps a day of hours readable, with room for a clock
// change.
const maxHourlySpendingRange = 49 * time.Hour

// actionsSpending adds up the VM pools of an application by day or hour.
func (s *Server) actionsSpending(w http.ResponseWriter, r *http.Request) {
	a, ok := s.authorizedApp(w, r, r.PathValue("id"), "deployments:read")
	if !ok {
		return
	}
	q := r.URL.Query()
	from, to, location, group, err := spendingRange(q.Get("from"), q.Get("to"), q.Get("time_zone"), q.Get("group"), time.Now())
	if err != nil {
		problem(w, 400, "invalid_range", err.Error())
		return
	}
	service := q.Get("service")
	if len(service) > 63 {
		problem(w, 400, "invalid_range", "Name one of the application's runner pools.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out, err := s.Store.ActionsSpending(ctx, a.ID, service, spendingEdges(from, to, location, group))
	if err != nil {
		authFailure(w, err)
		return
	}
	write(w, 200, struct {
		From     time.Time `json:"from"`
		To       time.Time `json:"to"`
		TimeZone string    `json:"time_zone"`
		Group    string    `json:"group"`
		store.ActionsSpending
	}{from, to, location.String(), group, out})
}

// spendingRange reads and bounds a range. Without one it is the last 30 days,
// counted in calendar days of the time zone, today included.
func spendingRange(fromText, toText, zone, group string, now time.Time) (from, to time.Time, location *time.Location, by string, err error) {
	location, err = time.LoadLocation(cmp.Or(zone, "UTC"))
	if err != nil || zone == "Local" || len(zone) > 64 {
		return from, to, nil, "", errors.New("time_zone must be an IANA name such as Europe/Berlin")
	}
	group = cmp.Or(group, "day")
	if group != "day" && group != "hour" && group != "week" {
		return from, to, nil, "", errors.New("group must be hour, day or week")
	}
	to = now.UTC().Truncate(time.Second)
	if toText != "" {
		if to, err = time.Parse(time.RFC3339, toText); err != nil {
			return from, to, nil, "", errors.New("to must be an RFC 3339 time")
		}
	}
	if fromText == "" {
		year, month, day := to.In(location).Date()
		from = localMidnight(year, month, day-29, location)
	} else if from, err = time.Parse(time.RFC3339, fromText); err != nil {
		return from, to, nil, "", errors.New("from must be an RFC 3339 time")
	}
	from, to = from.UTC(), to.UTC()
	if !to.After(from) {
		return from, to, nil, "", errors.New("to must be after from")
	}
	if to.Sub(from) > store.ActionsVMUsageRetention+25*time.Hour {
		return from, to, nil, "", errors.New("the range can be at most 400 days")
	}
	if group == "hour" && to.Sub(from) > maxHourlySpendingRange {
		return from, to, nil, "", errors.New("hours can be shown for at most two days")
	}
	return from, to, location, group, nil
}

// localMidnight is the first instant of a day. Where the clocks change at
// midnight that is 01:00, or the first of two midnights, while time.Date may
// answer with the day before.
func localMidnight(year int, month time.Month, day int, location *time.Location) time.Time {
	utc := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	near := time.Date(year, month, day, 0, 0, 0, 0, location)
	first := near
	for _, side := range []time.Duration{12 * time.Hour, -12 * time.Hour} { // the offset before wins
		_, offset := near.Add(side).Zone()
		at := utc.Add(-time.Duration(offset) * time.Second).In(location)
		if at.Day() == utc.Day() && (first.Day() != utc.Day() || at.Before(first)) {
			first = at
		}
	}
	return first
}

// spendingEdges splits a range at the midnights, full hours or Mondays of a time
// zone. Days are calendar days there: 23 or 25 hours when the clocks change.
func spendingEdges(from, to time.Time, location *time.Location, group string) []time.Time {
	edges := []time.Time{from}
	local := from.In(location)
	year, month, day := local.Date()
	step := 1
	if group == "week" {
		day -= (int(local.Weekday()) + 6) % 7
		step = 7
	}
	for n := 1; ; n++ {
		next := localMidnight(year, month, day+n*step, location)
		if group == "hour" {
			next = local.Add(-time.Duration(local.Minute())*time.Minute - time.Duration(local.Second())*time.Second - time.Duration(local.Nanosecond())).Add(time.Duration(n) * time.Hour)
		}
		if !next.Before(to) {
			return append(edges, to)
		}
		if next = next.UTC(); next.After(edges[len(edges)-1]) {
			edges = append(edges, next)
		}
	}
}
