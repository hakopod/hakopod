package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
	"github.com/hakopod/hakopod/internal/store"
)

type usageRow struct {
	ID, Lifecycle, Source, Reason, Repository string
	Start, Seen                               time.Time
	End, Priced                               *time.Time
	Free                                      bool
	Price, OnDemand, Currency                 string
}

// usageRows reads the ledger, keyed by instance.
func usageRows(t *testing.T, db *store.Store) map[string]usageRow {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `SELECT instance_id,lifecycle,source,end_reason,repository,started_at,seen_at,ended_at,priced_at,free,COALESCE(price_per_hour::text,''),COALESCE(on_demand_per_hour::text,''),currency FROM actions_vm_usage`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]usageRow{}
	for rows.Next() {
		var v usageRow
		if err = rows.Scan(&v.ID, &v.Lifecycle, &v.Source, &v.Reason, &v.Repository, &v.Start, &v.Seen, &v.End, &v.Priced, &v.Free, &v.Price, &v.OnDemand, &v.Currency); err != nil {
			t.Fatal(err)
		}
		out[v.ID] = v
	}
	return out
}

func near(a, b time.Time) bool { return a.Sub(b).Abs() < 5*time.Second }

// usageHarness is vmHarness with the pool's application on record, as the
// sweep requires before it opens a row itself.
func usageHarness(t *testing.T) (*Server, *actionsFake, *vmFake, store.ActionsPool, store.ActionsCapacity) {
	t.Helper()
	s, f, cloud, p := vmHarness(t, 1)
	ctx := context.Background()
	for _, q := range []string{`INSERT INTO projects(name) VALUES('tenant-a') ON CONFLICT DO NOTHING`, `INSERT INTO environments(project,name) VALUES('tenant-a','production') ON CONFLICT DO NOTHING`} {
		if _, err := s.Store.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Store.Pool.Exec(ctx, `INSERT INTO applications(id,project,environment,name,spec) VALUES($1,'tenant-a','production','runners','{}')`, p.ApplicationID); err != nil {
		t.Fatal(err)
	}
	// The ledger is older than the VMs of these tests.
	if _, err := s.Store.Pool.Exec(ctx, `UPDATE schema_migrations SET applied_at=now()-interval '100 days' WHERE version=119`); err != nil {
		t.Fatal(err)
	}
	c, _, err := s.Store.ActionsCapacity(ctx, "aws-spot")
	if err != nil {
		t.Fatal(err)
	}
	return s, f, cloud, p, c
}

func TestActionsVMUsageFollowsAJob(t *testing.T) {
	s, f, cloud, p, c := usageHarness(t)
	ctx, target := context.Background(), actionsTarget(p)
	if err := s.reconcileActionsPool(ctx, target, p); err != nil {
		t.Fatal(err)
	}
	launched := time.Now().Add(-20 * time.Minute)
	i := cloud.instances["i-1"]
	i.State, i.LaunchedAt, i.Zone = "running", launched, "eu-central-1a"
	// Every replica and restart sweeps and reconciles again: still one row,
	// and the cloud's own launch time replaces ours.
	for range 3 {
		_ = s.reconcileActionsPool(ctx, target, p)
		if err := s.reapActionsCapacity(ctx, c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	rows := usageRows(t, s.Store)
	v := rows["i-1"]
	if len(rows) != 1 || v.Lifecycle != "spot" || v.Source != "cold" || v.End != nil || v.Reason != "" || v.Repository != "team/repo" || !near(v.Start, launched) || !near(v.Seen, time.Now()) {
		t.Fatalf("%+v", rows)
	}
	// The webhook names the run; another repository cannot claim the VM.
	slot := i.Tags[vm.TagSlot]
	for _, body := range []string{
		`{"action":"in_progress","workflow_job":{"id":1,"run_id":5,"runner_name":"hakopod-` + slot + `"},"repository":{"full_name":"other/repo"}}`,
		`{"action":"in_progress","workflow_job":{"id":2,"run_id":77,"runner_name":"hakopod-` + slot + `"},"repository":{"full_name":"team/repo"}}`,
	} {
		if err := s.recordActionsJob(ctx, defaultGitConnection("github"), []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	var run int64
	if err := s.Store.Pool.QueryRow(ctx, "SELECT run_id FROM actions_vm_usage").Scan(&run); err != nil || run != 77 {
		t.Fatal("run not recorded", run, err)
	}
	// The runner powered its VM off; the slot is cleaned up and deleted.
	stopped := time.Now().Add(-2 * time.Minute)
	i.State, i.StoppedAt = "terminated", stopped
	delete(f.runners, 1)
	p.Removed = true
	for range 3 {
		_ = s.reconcileActionsPool(ctx, target, p)
	}
	if slots, _ := s.Store.ActionsSlots(ctx, p.ApplicationID, p.Service); len(slots) != 0 {
		t.Fatal("slot kept", slots)
	}
	for range 2 {
		if err := s.reapActionsCapacity(ctx, c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	rows = usageRows(t, s.Store)
	if v = rows["i-1"]; len(rows) != 1 || v.End == nil || !near(*v.End, stopped) || v.Reason != "finished" || v.Free {
		t.Fatalf("%+v", rows)
	}
}

func TestActionsVMUsageEndings(t *testing.T) {
	s, _, cloud, p, c := usageHarness(t)
	ctx := context.Background()
	now := time.Now()
	start := now.Add(-30 * time.Minute)
	add := func(id string, change func(*vm.Instance)) *vm.Instance {
		i := &vm.Instance{ID: id, Type: "c7i.xlarge", Lifecycle: "spot", State: "running", Ran: true, LaunchedAt: start, Tags: map[string]string{
			vm.TagInstallation: "inst", vm.TagCapacity: "aws-spot", vm.TagPool: p.ApplicationID + "/" + p.Service, vm.TagSlot: store.NewID()}}
		if change != nil {
			change(i)
		}
		cloud.instances[id] = i
		return i
	}
	sweep := func() {
		t.Helper()
		if err := s.reapActionsCapacity(ctx, c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// A launch whose response was lost and whose slot is gone: seen by the
	// sweep, which also ends it.
	add("i-lost", nil)
	add("i-taken", func(i *vm.Instance) {
		i.State, i.StateReason, i.StoppedAt, i.FreeWithin = "terminated", "Server.SpotInstanceTermination", now.Add(-10*time.Minute), time.Hour
	})
	add("i-taken-late", func(i *vm.Instance) {
		i.LaunchedAt = now.Add(-2 * time.Hour)
		i.State, i.StateReason, i.StoppedAt, i.FreeWithin = "terminated", "Server.SpotInstanceTermination", now.Add(-10*time.Minute), time.Hour
	})
	// Not a job's machine, not this feature's time, and not an application.
	add("i-standby", func(i *vm.Instance) { i.Tags[vm.TagPoolState], i.State = "standby", "stopped" })
	add("i-builder", func(i *vm.Instance) { i.Tags[vm.TagPoolState] = "builder" })
	add("i-test", func(i *vm.Instance) { delete(i.Tags, vm.TagPool) })
	add("i-old", func(i *vm.Instance) {
		i.State, i.LaunchedAt, i.StoppedAt = "terminated", now.Add(-102*24*time.Hour), now.Add(-101*24*time.Hour)
	})
	add("i-foreign", func(i *vm.Instance) { i.Tags[vm.TagPool] = store.NewID() + "/runner" })
	sweep()
	rows := usageRows(t, s.Store)
	if len(rows) != 3 {
		t.Fatalf("%+v", rows)
	}
	if v := rows["i-lost"]; v.End == nil || !near(*v.End, now) || v.Reason != "other" || !near(v.Start, start) {
		t.Fatalf("reaped VM %+v", v)
	}
	if v := rows["i-taken"]; v.Reason != "interrupted" || !v.Free || !near(*v.End, now.Add(-10*time.Minute)) {
		t.Fatalf("first-hour interruption %+v", v)
	}
	if v := rows["i-taken-late"]; v.Reason != "interrupted" || v.Free {
		t.Fatalf("later interruption %+v", v)
	}
	// Seen again, and by a late reader of an old listing: nothing moves.
	sweep()
	late := *cloud.instances["i-lost"]
	late.State, late.StoppedAt = "running", time.Time{}
	s.sweepActionsVMUsage(ctx, c, now.Add(-time.Second), []vm.Instance{late})
	again := usageRows(t, s.Store)
	for id, v := range rows {
		if w := again[id]; w.End == nil || !w.End.Equal(*v.End) || w.Reason != v.Reason || !w.Start.Equal(v.Start) {
			t.Fatalf("%s moved from %+v to %+v", id, v, w)
		}
	}

	// The control plane was down for hours and the VM is gone from the list:
	// it ends when it was last seen, not when it was missed.
	last := now.Add(-5 * time.Hour)
	if _, err := s.Store.Pool.Exec(ctx, `UPDATE actions_vm_usage SET ended_at=NULL,end_reason='',started_at=$1,seen_at=$2 WHERE instance_id='i-lost'`, last.Add(-time.Hour), last); err != nil {
		t.Fatal(err)
	}
	delete(cloud.instances, "i-lost")
	sweep()
	v := usageRows(t, s.Store)["i-lost"]
	if v.End == nil || !near(*v.End, last.Add(time.Minute)) || v.Reason != "other" {
		t.Fatalf("vanished VM %+v", v)
	}
	// A listing can miss a VM; one seen running later was never gone.
	add("i-lost", func(i *vm.Instance) { i.LaunchedAt = last.Add(-time.Hour) })
	s.sweepActionsVMUsage(ctx, c, time.Now(), []vm.Instance{*cloud.instances["i-lost"]})
	if v = usageRows(t, s.Store)["i-lost"]; v.End != nil || v.Reason != "" {
		t.Fatalf("running VM stayed ended %+v", v)
	}
	// A fresh row waits for a listing that lags its launch.
	s.sweepActionsVMUsage(ctx, c, time.Now(), nil)
	if v = usageRows(t, s.Store)["i-lost"]; v.End != nil {
		t.Fatalf("fresh VM ended by a lagging list %+v", v)
	}
	// Its capacity is gone: after a day without news it cannot stay open.
	if err := s.Store.PruneActionsVMUsage(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if v = usageRows(t, s.Store)["i-lost"]; v.End == nil || !near(*v.End, now.Add(time.Minute)) {
		t.Fatalf("%+v", v)
	}
	if err := s.Store.PruneActionsVMUsage(ctx, now.Add(store.ActionsVMUsageRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rows = usageRows(t, s.Store); len(rows) != 0 {
		t.Fatalf("kept past retention %+v", rows)
	}
}

func TestActionsVMUsageOfAClaimedStandby(t *testing.T) {
	s, _, cloud, p, c := usageHarness(t)
	ctx, target := context.Background(), actionsTarget(p)
	if _, err := s.Store.Pool.Exec(ctx, `UPDATE installation_settings SET value=jsonb_set(value,'{capacities,0,warm_pool}','1') WHERE name='actions_capacity'`); err != nil {
		t.Fatal(err)
	}
	prepared := time.Now().Add(-48 * time.Hour)
	cloud.instances["i-warm"] = &vm.Instance{ID: "i-warm", Type: "c7i.xlarge", Lifecycle: "on-demand", State: "stopped", LaunchedAt: prepared, StoppedAt: prepared.Add(5 * time.Minute),
		Tags: map[string]string{vm.TagInstallation: "inst", vm.TagCapacity: "aws-spot", vm.TagPoolState: "standby", vm.TagImage: "ami-runson"}}
	if err := s.reapActionsCapacity(ctx, c, time.Now()); err != nil || len(usageRows(t, s.Store)) != 0 {
		t.Fatal("a waiting standby was counted", err)
	}
	if err := s.reconcileActionsPool(ctx, target, p); err != nil || len(cloud.claims) != 1 {
		t.Fatal(cloud.claims, err)
	}
	// Its start is not visible yet; it still reads as stopped two days ago.
	i := cloud.instances["i-warm"]
	i.State = "stopped"
	s.sweepActionsVMUsage(ctx, c, time.Now(), []vm.Instance{*i})
	v := usageRows(t, s.Store)["i-warm"]
	if v.Source != "standby" || v.Lifecycle != "on-demand" || v.End != nil || !near(v.Start, time.Now()) {
		t.Fatalf("claimed standby %+v", v)
	}
	i.State = "running"
	s.sweepActionsVMUsage(ctx, c, time.Now(), []vm.Instance{*i})
	if v = usageRows(t, s.Store)["i-warm"]; v.End != nil || !near(v.Start, time.Now()) {
		t.Fatalf("counted from before its claim %+v", v)
	}
	// The slot's cleanup ends it at once, however short the job was.
	runtime := &vmActionsRuntime{s: s}
	runtime.actionsRuntime = s.actionRuntime()
	if _, err := runtime.DeleteActionsPod(ctx, target, i.Tags[vm.TagSlot]); err != nil {
		t.Fatal(err)
	}
	if rows := usageRows(t, s.Store); len(rows) != 1 || rows["i-warm"].End == nil || rows["i-warm"].Reason != "finished" {
		t.Fatalf("%+v", rows)
	}
}

// pricedFake adds prices to the VM fake.
type pricedFake struct {
	*vmFake
	spot, onDemand       string
	spotErr, onDemandErr error
	reads                int
}

func (f *pricedFake) prices(price string, err error) (vm.Prices, error) {
	f.reads++
	if err != nil {
		return vm.Prices{}, err
	}
	point, err := vm.NewPrice(time.Time{}, price)
	return vm.Prices{Points: []vm.PricePoint{point}, Currency: "USD", Source: "test"}, err
}
func (f *pricedFake) SpotPrices(context.Context, string, string, time.Time, time.Time) (vm.Prices, error) {
	return f.prices(f.spot, f.spotErr)
}
func (f *pricedFake) OnDemandPrice(context.Context, string) (vm.Prices, error) {
	return f.prices(f.onDemand, f.onDemandErr)
}

func TestActionsVMPrices(t *testing.T) {
	s, _, cloud, p, c := usageHarness(t)
	ctx, target := context.Background(), actionsTarget(p)
	denied := errors.New("AccessDeniedException")
	fake := &pricedFake{vmFake: cloud, spotErr: errors.New("timeout"), onDemandErr: denied, spot: "0.0712", onDemand: "0.2037"}
	s.actionsVMClient = func(context.Context, store.ActionsCapacity, string) (vm.Provider, error) { return fake, nil }
	// Launching asks for no price, so a price API that fails cannot stop it.
	if err := s.reconcileActionsPool(ctx, target, p); err != nil || fake.reads != 0 {
		t.Fatal(fake.reads, err)
	}
	i := cloud.instances["i-1"]
	i.State, i.LaunchedAt, i.Ran = "running", time.Now().Add(-time.Hour), true
	cache := &actionsVMPrices{entries: map[string]*actionsVMPrice{}}
	now := time.Now()
	price := func(after time.Duration) usageRow {
		t.Helper()
		s.priceActionsVMs(ctx, cache, now.Add(after))
		return usageRows(t, s.Store)["i-1"]
	}
	// AWS prices a zone: nothing to ask before the VM's zone is known.
	if v := price(0); v.Price != "" || fake.reads != 1 {
		t.Fatal(v, fake.reads)
	}
	i.Zone = "eu-central-1a"
	s.sweepActionsVMUsage(ctx, c, now, []vm.Instance{*i})
	if v := price(time.Second); v.Price != "" || v.Priced != nil || fake.reads != 2 {
		t.Fatal(v, fake.reads)
	}
	// Failures back off: a minute, then two, up to an hour.
	price(30 * time.Second)
	if fake.reads != 2 {
		t.Fatal("retried inside the backoff", fake.reads)
	}
	price(62 * time.Second)
	price(122 * time.Second)
	if fake.reads != 4 {
		t.Fatal("backoff did not grow", fake.reads)
	}
	// The spot price arrives; on-demand stays refused and unknown.
	fake.spotErr = nil
	v := price(10 * time.Minute)
	if v.Price != "0.0712000000" || v.Currency != "USD" || v.Priced == nil || v.OnDemand != "" {
		t.Fatalf("%+v", v)
	}
	// Ending makes the price due again, for the hours it did not cover.
	fake.spot = "0.0800"
	i.State, i.StoppedAt = "terminated", time.Now()
	s.sweepActionsVMUsage(ctx, c, time.Now(), []vm.Instance{*i})
	if v = usageRows(t, s.Store)["i-1"]; v.Priced != nil || v.Price != "0.0712000000" {
		t.Fatalf("%+v", v)
	}
	if v = price(11 * time.Minute); v.Price != "0.0800000000" || v.Priced == nil {
		t.Fatalf("%+v", v)
	}
	// The permission is granted later: past VMs are filled in, once.
	fake.onDemandErr = nil
	if _, err := s.Store.Pool.Exec(ctx, `INSERT INTO actions_vm_usage(instance_id,slot_id,application_id,service,capacity,cloud,region,instance_type,lifecycle,started_at,seen_at,ended_at)
 VALUES('i-full','s',$1,'runner','aws-spot','aws','eu-central-1','c7i.xlarge','on-demand',now()-interval '100 days',now(),now()),
 ('i-other-region','s',$1,'runner','aws-spot','aws','us-east-1','c7i.xlarge','on-demand',now(),now(),now()),
 ('i-gcp','s',$1,'runner','aws-spot','gcp','eu-central-1','c7i.xlarge','spot',now(),now(),now())`, p.ApplicationID); err != nil {
		t.Fatal(err)
	}
	v = price(3 * time.Hour)
	rows := usageRows(t, s.Store)
	if v.OnDemand != "0.2037000000" || v.Price != "0.0800000000" || rows["i-full"].Price != "0.2037000000" || rows["i-other-region"].Price != "" || rows["i-gcp"].Price != "" {
		t.Fatalf("%+v", rows)
	}
	reads := fake.reads
	price(4 * time.Hour)
	if fake.reads != reads {
		t.Fatal("a known price was read again")
	}
}

type usageSeed struct {
	id, service, cloud, kind, lifecycle, repository string
	start, end                                      time.Time
	reason, price, full, currency                   string
	free                                            bool
}

func seedUsage(t *testing.T, db *store.Store, application string, seeds ...usageSeed) {
	t.Helper()
	for _, v := range seeds {
		var end *time.Time
		if !v.end.IsZero() {
			end = &v.end
		}
		if _, err := db.Pool.Exec(context.Background(), `INSERT INTO actions_vm_usage(instance_id,slot_id,application_id,service,capacity,cloud,region,instance_type,lifecycle,repository,started_at,seen_at,ended_at,end_reason,free,price_per_hour,on_demand_per_hour,currency)
 VALUES($1,$1,$2,$3,'c',$4,'r',$5,$6,$7,$8,now(),$9,$10,$11,NULLIF($12,'')::numeric,NULLIF($13,'')::numeric,$14)`,
			v.id, application, v.service, v.cloud, v.kind, v.lifecycle, v.repository, v.start, end, v.reason, v.free, v.price, v.full, v.currency); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActionsSpendingAddsUp(t *testing.T) {
	db := actionsDatabase(t)
	ctx := context.Background()
	at := func(day, hour, minute, second int) time.Time {
		return time.Date(2026, 3, day, hour, minute, second, 0, time.UTC)
	}
	seedUsage(t, db, "app",
		// Over midnight UTC: half an hour on each side.
		usageSeed{id: "night", service: "linux", cloud: "aws", kind: "c7i.xlarge", lifecycle: "spot", repository: "team/web", start: at(10, 23, 30, 0), end: at(11, 0, 30, 0), reason: "finished", price: "0.08", full: "0.20", currency: "USD"},
		// Ten seconds are charged as a minute.
		usageSeed{id: "short", service: "linux", cloud: "aws", kind: "c7i.xlarge", lifecycle: "on-demand", repository: "team/web", start: at(11, 5, 0, 0), end: at(11, 5, 0, 10), reason: "finished", price: "0.60", full: "0.60", currency: "USD"},
		// Taken back in its first hour: free, but its machine time counts.
		usageSeed{id: "taken", service: "linux", cloud: "aws", kind: "m7i.xlarge", lifecycle: "spot", repository: "team/api", start: at(11, 6, 0, 0), end: at(11, 6, 30, 0), reason: "interrupted", price: "1", currency: "USD", free: true},
		// Azure rounds 6m45s down to six minutes, and bills this one in euros.
		usageSeed{id: "azure", service: "arm", cloud: "azure", kind: "Standard_D4as_v5", lifecycle: "on-demand", repository: "team/api", start: at(11, 7, 0, 0), end: at(11, 7, 6, 45), reason: "finished", price: "1", full: "1", currency: "EUR"},
		// No price: hours, never zero money.
		usageSeed{id: "gcp", service: "arm", cloud: "gcp", kind: "c4a-standard-2", lifecycle: "spot", start: at(12, 1, 0, 0), end: at(12, 2, 0, 0), reason: "finished"},
		// Ends as the range starts, and starts as it ends.
		usageSeed{id: "before", service: "linux", cloud: "aws", kind: "x", lifecycle: "spot", start: at(9, 1, 0, 0), end: at(10, 0, 0, 0), reason: "finished", price: "9", currency: "USD"},
		usageSeed{id: "after", service: "linux", cloud: "aws", kind: "x", lifecycle: "spot", start: at(13, 0, 0, 0), end: at(13, 1, 0, 0), reason: "finished", price: "9", currency: "USD"})
	seedUsage(t, db, "someone-else", usageSeed{id: "foreign", service: "linux", cloud: "aws", kind: "x", lifecycle: "spot", start: at(11, 0, 0, 0), end: at(12, 0, 0, 0), price: "9", currency: "USD"})

	days := spendingEdges(at(10, 0, 0, 0), at(13, 0, 0, 0), time.UTC, "day")
	got, err := db.ActionsSpending(ctx, "app", "", days)
	if err != nil {
		t.Fatal(err)
	}
	usd := store.ActionsSpendingAmount{Currency: "USD", AmountMicros: 90000, SpotMicros: 80000, OnDemandMicros: 10000, SavedMicros: 120000, SavedVMs: 1}
	eur := store.ActionsSpendingAmount{Currency: "EUR", AmountMicros: 100000, OnDemandMicros: 100000}
	if a := got.Totals.Amounts; len(a) != 2 || a[0] != eur || a[1] != usd {
		t.Fatalf("totals %+v", got.Totals)
	}
	if v := got.Totals; v.VMs != 5 || v.VMSeconds != 3600+10+1800+405+3600 || v.InterruptedVMs != 1 || v.UnpricedVMs != 1 || v.UnpricedSeconds != 3600 {
		t.Fatalf("totals %+v", v)
	}
	if len(got.Buckets) != 3 || got.Buckets[0].Amounts[0].AmountMicros != 40000 || got.Buckets[0].VMSeconds != 1800 || got.Buckets[1].VMs != 4 || got.Buckets[1].Amounts[1].AmountMicros != 50000 ||
		got.Buckets[2].UnpricedVMs != 1 || got.Buckets[2].UnpricedSpotVMs != 1 || got.Totals.UnpricedSpotVMs != 1 || len(got.Buckets[2].Amounts) != 0 {
		t.Fatalf("days %+v", got.Buckets)
	}
	names := func(rows []store.ActionsSpendingRow) (out []string) {
		for _, v := range rows {
			out = append(out, v.Name)
		}
		return out
	}
	if fmt.Sprint(names(got.ByService), got.Services) != "[linux arm] [arm linux]" || len(got.ByType) != 4 || len(got.ByRepository) != 3 || got.Truncated {
		t.Fatal(names(got.ByService), got.Services, names(got.ByType), names(got.ByRepository))
	}
	if len(got.Unpriced) != 1 || got.Unpriced[0] != (store.ActionsSpendingUnpriced{Cloud: "gcp", Lifecycle: "spot", Reason: "unsupported", VMs: 1, VMSeconds: 3600}) {
		t.Fatalf("%+v", got.Unpriced)
	}
	// One pool only.
	if got, err = db.ActionsSpending(ctx, "app", "arm", days); err != nil || got.Totals.VMs != 2 || len(got.Services) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	// Berlin's midnight is 23:00 UTC: the whole run is on its 11 March.
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	days = spendingEdges(at(9, 23, 0, 0), at(12, 23, 0, 0), berlin, "day")
	if got, err = db.ActionsSpending(ctx, "app", "linux", days); err != nil || got.Buckets[0].VMs != 1 || got.Buckets[0].VMSeconds != 3600 || got.Buckets[1].VMs != 3 || got.Buckets[1].VMSeconds != 3600+10+1800 {
		t.Fatalf("%+v %v", got.Buckets, err)
	}
	// Splitting a range never changes its total.
	hours := spendingEdges(at(10, 12, 0, 0), at(12, 12, 0, 0), time.UTC, "hour")
	got, err = db.ActionsSpending(ctx, "app", "linux", hours)
	if err != nil || len(got.Buckets) != 48 || got.Totals.Amounts[0] != usd {
		t.Fatalf("%+v %v", got.Totals, err)
	}

	// Taken back exactly at midnight: it ran, and was interrupted, on the day before.
	seedUsage(t, db, "edge", usageSeed{id: "edge", service: "s", cloud: "aws", kind: "x", lifecycle: "spot", start: at(10, 23, 0, 0), end: at(11, 0, 0, 0), reason: "interrupted", price: "1", currency: "USD"},
		usageSeed{id: "edge-od", service: "s", cloud: "aws", kind: "x", lifecycle: "on-demand", start: at(11, 1, 0, 0), end: at(11, 2, 0, 0), reason: "finished"})
	got, err = db.ActionsSpending(ctx, "edge", "", spendingEdges(at(10, 0, 0, 0), at(12, 0, 0, 0), time.UTC, "day"))
	if err != nil || got.Totals.InterruptedVMs != 1 || got.Buckets[0].InterruptedVMs != 1 || got.Buckets[1].InterruptedVMs != 0 || got.Totals.UnpricedVMs != 1 || got.Totals.UnpricedSpotVMs != 0 {
		t.Fatalf("%+v %v", got, err)
	}

	// A running VM counts up to now, but not on and on without news.
	now := time.Now()
	seedUsage(t, db, "live", usageSeed{id: "live", service: "s", cloud: "aws", kind: "x", lifecycle: "spot", start: now.Add(-time.Hour), price: "0.36", currency: "USD"},
		usageSeed{id: "silent", service: "silent", cloud: "aws", kind: "x", lifecycle: "spot", start: now.Add(-6 * time.Hour), price: "0.36", currency: "USD"})
	if _, err = db.Pool.Exec(ctx, "UPDATE actions_vm_usage SET seen_at=now()-interval '5 hours' WHERE instance_id='silent'"); err != nil {
		t.Fatal(err)
	}
	got, err = db.ActionsSpending(ctx, "live", "", []time.Time{now.Add(-24 * time.Hour), now.Add(24 * time.Hour)})
	if err != nil || got.ByService[0].Name != "silent" || (got.ByService[0].VMSeconds-4200)/5 != 0 || (got.ByService[1].VMSeconds-3600)/5 != 0 {
		t.Fatalf("%+v %v", got.ByService, err)
	}
}

func TestSpendingRange(t *testing.T) {
	now := time.Date(2026, 4, 2, 9, 30, 15, 5, time.UTC)
	from, to, location, group, err := spendingRange("", "", "Europe/Berlin", "", now)
	if err != nil || group != "day" || from.Format(time.RFC3339) != "2026-03-03T23:00:00Z" || to.Format(time.RFC3339) != "2026-04-02T09:30:15Z" {
		t.Fatal(from, to, group, err)
	}
	edges := spendingEdges(from, to, location, group)
	if len(edges) != 31 {
		t.Fatal(len(edges), edges)
	}
	short := 0
	for i := range edges[1:] {
		if d := edges[i+1].Sub(edges[i]); d == 23*time.Hour { // 29 March
			short++
		}
	}
	if short != 1 {
		t.Fatal("the clock change was not a short day", edges)
	}
	// Half-hour zones still get full local hours, and a partial first one.
	india, _ := time.LoadLocation("Asia/Kolkata")
	edges = spendingEdges(now, now.Add(3*time.Hour), india, "hour")
	if len(edges) != 5 || edges[1].Format(time.RFC3339) != "2026-04-02T10:30:00Z" || !edges[4].Equal(now.Add(3*time.Hour)) {
		t.Fatal(edges)
	}
	for _, v := range [][4]string{
		{"2026-04-02T00:00:00Z", "2026-04-01T00:00:00Z", "", ""}, {"yesterday", "", "", ""}, {"", "soon", "", ""}, {"", "", "Mars/Base", ""}, {"", "", "Local", ""},
		{"2020-01-01T00:00:00Z", "", "", ""}, {"", "", "", "month"}, {"", "", "", "hour"},
	} {
		if _, _, _, _, err = spendingRange(v[0], v[1], v[2], v[3], now); err == nil {
			t.Fatal("accepted", v)
		}
	}
}

func TestActionsSpendingAPI(t *testing.T) {
	f := newAppLogFixture(t)
	ctx := context.Background()
	start := time.Now().Add(-2 * time.Hour)
	seedUsage(t, f.db, f.appID, usageSeed{id: "i-1", service: "web", cloud: "aws", kind: "c7i.xlarge", lifecycle: "spot", repository: "team/web", start: start, end: start.Add(time.Hour), reason: "finished", price: "0.07", currency: "USD"})
	owner, err := f.db.Authenticate(ctx, f.admin)
	if err != nil {
		t.Fatal(err)
	}
	key := func(project, environment, application string) string {
		t.Helper()
		_, raw, err := f.db.CreateKey(ctx, owner, store.KeyInput{Name: "reader", Project: project, Environment: environment, Application: application, Permissions: []string{"deployments:read"}, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, err = f.db.Pool.Exec(ctx, "INSERT INTO projects(name) VALUES('elsewhere')"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Pool.Exec(ctx, "INSERT INTO environments(project,name) VALUES('elsewhere','development'),('demo','staging')"); err != nil {
		t.Fatal(err)
	}
	reader := key("demo", "development", "first")
	path := "/applications/" + f.appID + "/actions/spending"
	code, body := f.call(t, "GET", path+"?time_zone=Europe/Berlin", reader, nil)
	totals, _ := body["totals"].(map[string]any)
	if code != 200 || totals["vms"] != 1.0 || body["time_zone"] != "Europe/Berlin" || body["group"] != "day" || len(body["buckets"].([]any)) != 30 || body["counting_since"] == "" {
		out, _ := json.Marshal(body)
		t.Fatal(code, string(out))
	}
	if code, body = f.call(t, "GET", path+"?group=hour", reader, nil); code != 400 {
		t.Fatal(code, body)
	}
	if code, body = f.call(t, "GET", "/applications/"+f.appID+"/actions", reader, nil); code != 200 || body["vm_usage"] != true {
		t.Fatal(code, body)
	}
	if code, body = f.call(t, "GET", "/applications/"+f.otherID+"/actions", f.admin, nil); code != 200 || body["vm_usage"] != false {
		t.Fatal(code, body)
	}
	// Another project, environment or application gets what viewing gets.
	for _, outsider := range []string{key("elsewhere", "development", ""), key("demo", "staging", ""), key("demo", "development", "second"), f.reader1} {
		seen, _ := f.call(t, "GET", "/applications/"+f.appID, outsider, nil)
		if code, body = f.call(t, "GET", path, outsider, nil); code != seen || code == 200 || body["totals"] != nil {
			t.Fatal("spending read from outside its scope", code, seen, body)
		}
	}
}
