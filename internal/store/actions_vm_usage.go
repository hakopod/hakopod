package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
	"github.com/jackc/pgx/v5"
)

// ActionsVMUsageRetention is how long an ended VM stays in the usage ledger:
// 13 months and a few days, so a month can be compared with last year's.
const ActionsVMUsageRetention = 400 * 24 * time.Hour

// actionsVMUsageMigration is the version that created the ledger. The time it
// was applied is when counting began.
const actionsVMUsageMigration = 119

// startActionsVMUsage opens the ledger row of the slot a statement updated. It
// always inserts or updates one row, so the statement still counts the slot.
const startActionsVMUsage = ` INSERT INTO actions_vm_usage(instance_id,slot_id,application_id,service,capacity,cloud,region,instance_type,lifecycle,source,repository,started_at,seen_at)
 SELECT s.instance_id,s.id,s.application_id,s.service,COALESCE(s.config->'actions'->>'capacity',''),COALESCE(c->>'cloud',''),COALESCE(c->>'region',''),s.instance_type,s.instance_lifecycle,
 COALESCE(NULLIF(s.instance_source,''),'cold'),COALESCE(s.config->'actions'->>'repository',''),now(),now() FROM slot s
 LEFT JOIN installation_settings i ON i.name='actions_capacity'
 LEFT JOIN LATERAL jsonb_array_elements(i.value->'capacities') c ON c->>'name'=s.config->'actions'->>'capacity'
 ON CONFLICT(instance_id) DO UPDATE SET slot_id=EXCLUDED.slot_id`

// ActionsVMObservation is what one look at the cloud says about a VM.
type ActionsVMObservation struct {
	InstanceID    string     `json:"instance_id"`
	SlotID        string     `json:"slot_id"`
	ApplicationID string     `json:"application_id"`
	Service       string     `json:"service"`
	Capacity      string     `json:"capacity"`
	Cloud         string     `json:"cloud"`
	Region        string     `json:"region"`
	Zone          string     `json:"zone"`
	InstanceType  string     `json:"instance_type"`
	Lifecycle     string     `json:"lifecycle"`
	Source        string     `json:"source"`
	LaunchedAt    *time.Time `json:"launched_at"`
	StoppedAt     *time.Time `json:"stopped_at"`
	Ran           bool       `json:"ran"` // the cloud shows it got to run
	Charged       bool       `json:"charged"`
	Interrupted   bool       `json:"interrupted"`
	FreeSeconds   float64    `json:"free_seconds"`
	Reason        string     `json:"reason"` // finished or other, if it ended
}

const actionsVMObservations = `jsonb_to_recordset($1::jsonb) AS v(instance_id text,slot_id text,application_id text,service text,capacity text,cloud text,region text,zone text,
 instance_type text,lifecycle text,source text,launched_at timestamptz,stopped_at timestamptz,ran boolean,charged boolean,interrupted boolean,free_seconds float8,reason text)`

// lockActionsVMs takes rows in one order, so that overlapping writers wait for
// each other instead of deadlocking.
const lockActionsVMs = `SELECT instance_id FROM actions_vm_usage WHERE %s ORDER BY instance_id FOR UPDATE`

// A standby shows the stop of its preparation until its start appears, and
// only a run since its claim counts.
const (
	actionsVMRan     = `(v.ran AND (u.source<>'standby' OR v.charged OR v.launched_at>=u.started_at-interval '1 minute' OR v.stopped_at>=u.started_at))`
	actionsVMClaimed = `(u.source='standby' AND NOT v.charged AND $2::timestamptz<u.started_at+interval '3 minutes' AND COALESCE(v.stopped_at,'-infinity')<u.started_at)`
)

// ObserveActionsVMs writes what a look at the cloud at a given time showed.
// It is safe to repeat and to run out of order: a look older than the last
// news of a VM cannot reopen it, and a VM first seen running here gets its
// row. One that ended without ever running loses it.
func (s *Store) ObserveActionsVMs(ctx context.Context, at time.Time, seen []ActionsVMObservation) error {
	if len(seen) == 0 {
		return nil
	}
	ids := []string{}
	for _, v := range seen {
		ids = append(ids, v.InstanceID)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, fmt.Sprintf(lockActionsVMs, "instance_id=ANY($1)"), ids); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM actions_vm_usage u USING `+actionsVMObservations+`
 WHERE u.instance_id=v.instance_id AND NOT u.ran AND NOT v.charged AND NOT `+actionsVMRan+` AND NOT `+actionsVMClaimed, JSON(seen), at); err != nil {
		return err
	}
	// An end without a time is within a minute of the last news. The first end
	// a look showed stays: deleting a stopped VM later is no new end. seen_at
	// tells it from an end that was only estimated, which is after it.
	if _, err = tx.Exec(ctx, `UPDATE actions_vm_usage u SET zone=CASE WHEN v.zone='' THEN u.zone ELSE v.zone END,ran=u.ran OR `+actionsVMRan+`,started_at=n.started_at,seen_at=GREATEST(u.seen_at,$2),ended_at=n.ended_at,
 end_reason=CASE WHEN n.ended_at IS NULL THEN '' WHEN v.interrupted THEN 'interrupted' WHEN u.end_reason<>'' THEN u.end_reason ELSE v.reason END,
 free=f.free,
 priced_at=CASE WHEN u.cloud='aws' AND u.lifecycle='spot' AND n.ended_at IS DISTINCT FROM u.ended_at THEN NULL ELSE u.priced_at END
 FROM `+actionsVMObservations+`
 CROSS JOIN LATERAL (SELECT w.instance_id,CASE WHEN w.source='cold' THEN COALESCE(v.launched_at,w.started_at) ELSE w.started_at END AS started_at,w.seen_at,w.ended_at,w.free,
  CASE WHEN w.source='cold' OR v.stopped_at>=w.started_at THEN v.stopped_at END AS stopped_at FROM actions_vm_usage w WHERE w.instance_id=v.instance_id) c
 CROSS JOIN LATERAL (SELECT c.started_at,CASE WHEN v.charged THEN CASE WHEN $2>c.seen_at THEN NULL ELSE c.ended_at END
  WHEN c.ended_at<=c.seen_at THEN GREATEST(c.started_at,LEAST(c.ended_at,c.stopped_at))
  ELSE GREATEST(c.started_at,COALESCE(c.stopped_at,c.ended_at,LEAST($2::timestamptz,c.seen_at+interval '1 minute'))) END AS ended_at) n
 CROSS JOIN LATERAL (SELECT n.ended_at IS NOT NULL AND (c.free OR n.ended_at-n.started_at<make_interval(secs=>v.free_seconds)) AS free) f
 WHERE u.instance_id=v.instance_id AND NOT `+actionsVMClaimed+`
 AND (v.charged OR u.ended_at IS NULL OR n.ended_at<>u.ended_at OR (v.interrupted AND u.end_reason<>'interrupted') OR f.free<>u.free OR (u.zone='' AND v.zone<>'') OR (v.ran AND NOT u.ran))`, JSON(seen), at); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO actions_vm_usage(instance_id,slot_id,application_id,service,capacity,cloud,region,zone,instance_type,lifecycle,source,repository,ran,started_at,seen_at,ended_at,end_reason,free)
 SELECT v.instance_id,v.slot_id,v.application_id,v.service,v.capacity,v.cloud,v.region,v.zone,v.instance_type,v.lifecycle,v.source,
 COALESCE((SELECT p.config->'actions'->>'repository' FROM actions_pools p WHERE p.application_id=v.application_id AND p.service=v.service),''),true,
 n.started_at,GREATEST(n.started_at,$2),n.ended_at,CASE WHEN v.charged THEN '' WHEN v.interrupted THEN 'interrupted' ELSE v.reason END,
 n.ended_at IS NOT NULL AND n.ended_at-n.started_at<make_interval(secs=>v.free_seconds)
 FROM `+actionsVMObservations+`
 CROSS JOIN LATERAL (SELECT COALESCE(v.launched_at,$2) AS started_at,CASE WHEN NOT v.charged THEN GREATEST(COALESCE(v.launched_at,$2),COALESCE(v.stopped_at,v.launched_at,$2)) END AS ended_at) n
 WHERE v.ran AND (v.charged OR v.source='cold') AND EXISTS(SELECT 1 FROM applications a WHERE a.id=v.application_id)
 AND (v.charged OR n.ended_at>=(SELECT applied_at FROM schema_migrations WHERE version=$3))
 ORDER BY v.instance_id ON CONFLICT(instance_id) DO NOTHING`, JSON(seen), at, actionsVMUsageMigration); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CloseVanishedActionsVMs ends the open rows of a capacity whose VMs a
// complete listing no longer shows, within a minute of when they were last
// seen. Fresh rows wait: listings lag a launch.
func (s *Store) CloseVanishedActionsVMs(ctx context.Context, capacity string, at time.Time, listed []string) error {
	_, err := s.Pool.Exec(ctx, fmt.Sprintf(closeActionsVMs, "capacity=$2 AND seen_at<$1::timestamptz-interval '90 seconds' AND NOT instance_id=ANY($3)"), at, capacity, listed)
	return err
}

const closeActionsVMs = `UPDATE actions_vm_usage SET ended_at=GREATEST(started_at,LEAST($1::timestamptz,seen_at+interval '1 minute')),end_reason='other',
 priced_at=CASE WHEN cloud='aws' AND lifecycle='spot' THEN NULL ELSE priced_at END
 WHERE instance_id IN (` + lockActionsVMs + `) AND ended_at IS NULL`

// PruneActionsVMUsage drops rows past their retention, and ends rows without
// news for a day: their capacity is gone or cannot be reached. A VM that is
// seen running again reopens its row.
func (s *Store) PruneActionsVMUsage(ctx context.Context, at time.Time) error {
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(closeActionsVMs, "seen_at<$1::timestamptz-interval '1 day'"), at); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, `DELETE FROM actions_vm_usage WHERE ended_at<$1`, at.Add(-ActionsVMUsageRetention))
	return err
}

// RecordActionsVMJob notes which run used a slot's VM. The delivering
// connection's scope bounds which pools it can reach, and the repository must
// belong to the pool's own GitHub target.
func (s *Store) RecordActionsVMJob(ctx context.Context, slot, repository string, runID int64, project, environment string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE actions_vm_usage u SET repository=$2,run_id=$3 FROM actions_pools p WHERE u.slot_id=$1 AND u.run_id=0
 AND p.application_id=u.application_id AND p.service=u.service AND ($4='' OR (p.project=$4 AND p.environment=$5))
 AND (lower(p.config->'actions'->>'repository')=lower($2) OR lower(p.config->'actions'->>'organization')=lower(split_part($2,'/',1)))`, slot, repository, runID, project, environment)
	return err
}

// ActionsVMPriceKey is a machine whose price is still to be read.
type ActionsVMPriceKey struct {
	Capacity, Cloud, Region, InstanceType, Zone string
	From, To                                    time.Time
}

// PendingActionsSpotPrices lists spot pools with VMs to price, newest first.
// AWS keeps 90 days of price history, and names zones per account.
func (s *Store) PendingActionsSpotPrices(ctx context.Context) ([]ActionsVMPriceKey, error) {
	return s.pendingActionsPrices(ctx, `SELECT capacity,cloud,region,instance_type,zone,min(started_at),max(COALESCE(ended_at,seen_at)) FROM actions_vm_usage
 WHERE lifecycle='spot' AND priced_at IS NULL AND cloud<>'gcp' AND (cloud<>'aws' OR zone<>'' AND started_at>now()-interval '89 days')
 GROUP BY capacity,cloud,region,instance_type,zone ORDER BY max(started_at) DESC LIMIT 1000`)
}

// PendingActionsOnDemandPrices lists machines without an on-demand price. The
// price is public and the same in every account, so no capacity is named.
func (s *Store) PendingActionsOnDemandPrices(ctx context.Context) ([]ActionsVMPriceKey, error) {
	return s.pendingActionsPrices(ctx, `SELECT '',cloud,region,instance_type,'',min(started_at),max(started_at) FROM actions_vm_usage
 WHERE on_demand_per_hour IS NULL AND cloud<>'gcp' GROUP BY cloud,region,instance_type ORDER BY max(started_at) DESC LIMIT 1000`)
}

func (s *Store) pendingActionsPrices(ctx context.Context, query string) ([]ActionsVMPriceKey, error) {
	rows, err := s.Pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v ActionsVMPriceKey, err error) {
		err = row.Scan(&v.Capacity, &v.Cloud, &v.Region, &v.InstanceType, &v.Zone, &v.From, &v.To)
		return v, err
	})
}

// SaveActionsSpotPrices prices every VM of a key for the time it ran. A VM
// that ended since is left for the next pass, which sees its whole run.
func (s *Store) SaveActionsSpotPrices(ctx context.Context, key ActionsVMPriceKey, prices vm.Prices) error {
	rows, err := s.Pool.Query(ctx, `SELECT instance_id,started_at,COALESCE(ended_at,seen_at),ended_at FROM actions_vm_usage
 WHERE lifecycle='spot' AND priced_at IS NULL AND cloud<>'gcp' AND capacity=$1 AND region=$2 AND instance_type=$3 AND zone=$4 AND cloud=$5 AND started_at>=$6 LIMIT 5000`,
		key.Capacity, key.Region, key.InstanceType, key.Zone, key.Cloud, key.From)
	if err != nil {
		return err
	}
	ids, averages, ends := []string{}, []string{}, []*time.Time{}
	var id string
	var from, to time.Time
	var ended *time.Time
	if _, err = pgx.ForEachRow(rows, []any{&id, &from, &to, &ended}, func() error {
		average, err := prices.Average(from, to)
		if err == nil {
			ids, averages, ends = append(ids, id), append(averages, average.FloatString(10)), append(ends, ended)
		}
		return err
	}); err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `WITH l AS MATERIALIZED (`+fmt.Sprintf(lockActionsVMs, "instance_id=ANY($1)")+`) UPDATE actions_vm_usage u SET price_per_hour=x.price::numeric,currency=$4,price_source=$5,priced_at=now()
 FROM unnest($1::text[],$2::text[],$3::timestamptz[]) AS x(id,price,ended_at) JOIN l ON l.instance_id=x.id WHERE u.instance_id=x.id AND u.ended_at IS NOT DISTINCT FROM x.ended_at`, ids, averages, ends, prices.Currency, prices.Source)
	return err
}

// SaveActionsPriceError notes on the VMs still without a price why it could not
// be read: denied, unlisted, failed or no_capacity.
func (s *Store) SaveActionsPriceError(ctx context.Context, key ActionsVMPriceKey, lifecycle, reason string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE actions_vm_usage SET price_error=$7 WHERE instance_id IN (`+fmt.Sprintf(lockActionsVMs, `lifecycle=$1 AND cloud=$2 AND region=$3 AND instance_type=$4
 AND ($1<>'spot' OR (capacity=$5 AND zone=$6)) AND price_per_hour IS NULL AND price_error<>$7`)+`)`, lifecycle, key.Cloud, key.Region, key.InstanceType, key.Capacity, key.Zone, reason)
	return err
}

// SaveActionsOnDemandPrice fills the on-demand price in for every VM of a type
// and region that has none, however long ago it ran.
func (s *Store) SaveActionsOnDemandPrice(ctx context.Context, key ActionsVMPriceKey, prices vm.Prices) error {
	average, err := prices.Average(key.To, key.To)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `UPDATE actions_vm_usage SET on_demand_per_hour=$4::text::numeric,
 price_per_hour=CASE WHEN lifecycle='spot' THEN price_per_hour ELSE $4::text::numeric END,currency=CASE WHEN lifecycle='spot' THEN currency ELSE $5 END,
 price_source=CASE WHEN lifecycle='spot' THEN price_source ELSE $6 END,priced_at=CASE WHEN lifecycle='spot' THEN priced_at ELSE now() END
 WHERE instance_id IN (`+fmt.Sprintf(lockActionsVMs, "on_demand_per_hour IS NULL AND cloud<>'gcp' AND cloud=$1 AND region=$2 AND instance_type=$3")+`)`, key.Cloud, key.Region, key.InstanceType, average.FloatString(10), prices.Currency, prices.Source)
	return err
}

// ActionsVMsUsed reports whether an application runs or ran jobs on VMs.
func (s *Store) ActionsVMsUsed(ctx context.Context, application string) (bool, error) {
	var used bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM actions_vm_usage WHERE application_id=$1)
 OR EXISTS(SELECT 1 FROM actions_pools WHERE application_id=$1 AND NOT removed AND COALESCE(config->'actions'->>'capacity','')<>'')`, application).Scan(&used)
	return used, err
}

// ActionsSpendingAmount is money in one currency, in millionths of its unit.
type ActionsSpendingAmount struct {
	Currency       string `json:"currency"`
	AmountMicros   int64  `json:"amount_micros"`
	SpotMicros     int64  `json:"spot_micros"`
	OnDemandMicros int64  `json:"on_demand_micros"`
	// SavedMicros compares spot VMs with on-demand prices, for the SavedVMs
	// whose on-demand price is known.
	SavedMicros int64 `json:"saved_micros"`
	SavedVMs    int64 `json:"saved_vms"`
}

// ActionsSpendingGroup is the use of a set of VMs. Unpriced VMs are in the
// machine time and counts but not in any amount.
type ActionsSpendingGroup struct {
	Amounts         []ActionsSpendingAmount `json:"amounts"`
	VMSeconds       int64                   `json:"vm_seconds"`
	VMs             int64                   `json:"vms"`
	InterruptedVMs  int64                   `json:"interrupted_vms"`
	UnpricedVMs     int64                   `json:"unpriced_vms"`
	UnpricedSpotVMs int64                   `json:"unpriced_spot_vms"`
	UnpricedSeconds int64                   `json:"unpriced_seconds"`
}

type ActionsSpendingBucket struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	ActionsSpendingGroup
}

type ActionsSpendingRow struct {
	Name string `json:"name"`
	ActionsSpendingGroup
}

// ActionsSpendingUnpriced says why VMs have no price: pending, denied,
// unlisted, failed and no_capacity are still tried; unsupported and expired
// are not.
type ActionsSpendingUnpriced struct {
	Cloud     string `json:"cloud"`
	Lifecycle string `json:"lifecycle"`
	Reason    string `json:"reason"`
	VMs       int64  `json:"vms"`
	VMSeconds int64  `json:"vm_seconds"`
}

type ActionsSpending struct {
	CountingSince time.Time                 `json:"counting_since"`
	Services      []string                  `json:"services"`
	HasUsage      bool                      `json:"has_usage"`
	Totals        ActionsSpendingGroup      `json:"totals"`
	Buckets       []ActionsSpendingBucket   `json:"buckets"`
	ByService     []ActionsSpendingRow      `json:"by_service"`
	ByType        []ActionsSpendingRow      `json:"by_instance_type"`
	ByRepository  []ActionsSpendingRow      `json:"by_repository"`
	Unpriced      []ActionsSpendingUnpriced `json:"unpriced"`
	Truncated     bool                      `json:"truncated"`
}

const actionsSpendingRows = 50

// ActionsSpending adds up an application's VMs between consecutive edges, at
// least two. service narrows it to one pool; empty is every pool. Only the
// part of a run inside the range counts, and a run over an edge is split there.
//
// Charged time follows each cloud: at least a minute, by the second, on AWS
// and Compute Engine; whole minutes, rounded down, on Azure; nothing for a VM
// the cloud took back early. A running VM counts up to now, or ten minutes
// past its last news if the cloud cannot be read.
func (s *Store) ActionsSpending(ctx context.Context, application, service string, edges []time.Time) (ActionsSpending, error) {
	group := func() ActionsSpendingGroup { return ActionsSpendingGroup{Amounts: []ActionsSpendingAmount{}} }
	out := ActionsSpending{Totals: group(), Services: []string{}, Buckets: []ActionsSpendingBucket{}, ByService: []ActionsSpendingRow{}, ByType: []ActionsSpendingRow{}, ByRepository: []ActionsSpendingRow{}, Unpriced: []ActionsSpendingUnpriced{}}
	if len(edges) < 2 {
		return out, errors.New("spending needs a range")
	}
	for i, start := range edges[:len(edges)-1] {
		out.Buckets = append(out.Buckets, ActionsSpendingBucket{start, edges[i+1], group()})
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// Compiling this query takes far longer than running it.
	if _, err = tx.Exec(ctx, "SET LOCAL jit=off"); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT GREATEST(applied_at,now()-make_interval(secs=>$2)),
 ARRAY(SELECT service FROM actions_vm_usage WHERE application_id=$3 UNION SELECT service FROM actions_pools WHERE application_id=$3 AND NOT removed AND COALESCE(config->'actions'->>'capacity','')<>'' ORDER BY 1),
 EXISTS(SELECT 1 FROM actions_vm_usage WHERE application_id=$3)
 FROM schema_migrations WHERE version=$1`, actionsVMUsageMigration, ActionsVMUsageRetention.Seconds(), application).Scan(&out.CountingSince, &out.Services, &out.HasUsage); err != nil {
		return out, err
	}
	// A run is one piece per bucket. Outside the buckets its first piece stands
	// for it: counting distinct VMs instead sorts every grouping on disk.
	rows, err := tx.Query(ctx, `WITH runs AS (
 SELECT service,instance_type,repository,cloud,lifecycle,end_reason,free,price_per_hour,on_demand_per_hour,CASE WHEN price_per_hour IS NULL THEN '' ELSE currency END AS currency,
  CASE WHEN price_per_hour IS NOT NULL OR free THEN '' WHEN cloud='gcp' THEN 'unsupported'
  WHEN cloud='aws' AND lifecycle='spot' AND (started_at<=now()-interval '89 days' OR (zone='' AND ended_at IS NOT NULL)) THEN 'expired'
  WHEN price_error='' THEN 'pending' ELSE price_error END AS why,started_at AS s,stop AS e,
  CASE WHEN free THEN started_at
  WHEN cloud='azure' THEN started_at+floor(extract(epoch FROM stop-started_at)/60)*interval '1 minute'
  WHEN ended_at IS NULL THEN stop
  ELSE GREATEST(stop,started_at+interval '1 minute') END AS b
 FROM (SELECT *,GREATEST(started_at,COALESCE(ended_at,LEAST(now(),seen_at+interval '10 minutes'))) AS stop FROM actions_vm_usage
  WHERE application_id=$1 AND ($2='' OR service=$2) AND COALESCE(ended_at,'infinity'::timestamptz)>=$3::timestamptz-interval '1 minute' AND started_at<$4) u
), pieces AS (
 SELECT r.*,d.n,e>d.lo OR s>=d.lo AS here,(e>d.lo OR s>=d.lo) AND e<=d.hi AS ended_here,n=f.first AS first,
  GREATEST(0,extract(epoch FROM LEAST(e,d.hi)-GREATEST(s,d.lo))) AS seconds,
  GREATEST(0,extract(epoch FROM LEAST(b,d.hi)-GREATEST(s,d.lo))) AS charged
 FROM runs r CROSS JOIN LATERAL (SELECT GREATEST(1,width_bucket(s,$5::timestamptz[])) AS first) f
 CROSS JOIN LATERAL (SELECT n,($5::timestamptz[])[n] AS lo,($5::timestamptz[])[n+1] AS hi
  FROM generate_series(f.first,LEAST(cardinality($5::timestamptz[])-1,width_bucket(GREATEST(e,b),$5::timestamptz[]))) n) d
 WHERE GREATEST(e,b)>d.lo OR s>=d.lo
)
SELECT GROUPING(n,service,instance_type,repository,cloud),COALESCE(n,0),COALESCE(service,instance_type,repository,cloud,''),COALESCE(lifecycle,''),COALESCE(why,''),currency,
 COALESCE(round(1000000*sum(charged*price_per_hour)/3600),0)::bigint,
 COALESCE(round(1000000*sum(charged*price_per_hour) FILTER (WHERE lifecycle='spot')/3600),0)::bigint,
 COALESCE(round(1000000*sum(charged*(on_demand_per_hour-price_per_hour)) FILTER (WHERE lifecycle='spot')/3600),0)::bigint,
 CASE GROUPING(n) WHEN 0 THEN count(*) FILTER (WHERE here AND lifecycle='spot' AND on_demand_per_hour IS NOT NULL AND price_per_hour IS NOT NULL) ELSE count(*) FILTER (WHERE here AND first AND lifecycle='spot' AND on_demand_per_hour IS NOT NULL AND price_per_hour IS NOT NULL) END,
 round(sum(seconds))::bigint,CASE GROUPING(n) WHEN 0 THEN count(*) FILTER (WHERE here) ELSE count(*) FILTER (WHERE here AND first) END,
 count(*) FILTER (WHERE ended_here AND end_reason='interrupted'),
 CASE GROUPING(n) WHEN 0 THEN count(*) FILTER (WHERE here AND price_per_hour IS NULL AND NOT free) ELSE count(*) FILTER (WHERE here AND first AND price_per_hour IS NULL AND NOT free) END,
 CASE GROUPING(n) WHEN 0 THEN count(*) FILTER (WHERE here AND price_per_hour IS NULL AND NOT free AND lifecycle='spot') ELSE count(*) FILTER (WHERE here AND first AND price_per_hour IS NULL AND NOT free AND lifecycle='spot') END,
 COALESCE(round(sum(seconds) FILTER (WHERE price_per_hour IS NULL AND NOT free)),0)::bigint
FROM pieces GROUP BY GROUPING SETS ((currency),(n,currency),(service,currency),(instance_type,currency),(repository,currency),(cloud,lifecycle,why,currency))`,
		application, service, edges[0], edges[len(edges)-1], edges)
	if err != nil {
		return out, err
	}
	tables := map[int]map[string]*ActionsSpendingGroup{0b10111: {}, 0b11011: {}, 0b11101: {}}
	var set int
	var bucket, amount, spot, saved, savedVMs, seconds, vms, interrupted, unpriced, unpricedSpot, unpricedSeconds int64
	var name, lifecycle, why, currency string
	if _, err = pgx.ForEachRow(rows, []any{&set, &bucket, &name, &lifecycle, &why, &currency, &amount, &spot, &saved, &savedVMs, &seconds, &vms, &interrupted, &unpriced, &unpricedSpot, &unpricedSeconds}, func() error {
		g := &out.Totals
		switch set {
		case 0b11111:
		case 0b01111:
			g = &out.Buckets[bucket-1].ActionsSpendingGroup
		case 0b11110:
			if unpriced > 0 {
				out.Unpriced = append(out.Unpriced, ActionsSpendingUnpriced{name, lifecycle, why, unpriced, unpricedSeconds})
			}
			return nil
		default:
			if tables[set][name] == nil {
				v := group()
				tables[set][name] = &v
			}
			g = tables[set][name]
		}
		g.VMSeconds, g.VMs, g.InterruptedVMs = g.VMSeconds+seconds, g.VMs+vms, g.InterruptedVMs+interrupted
		g.UnpricedVMs, g.UnpricedSpotVMs, g.UnpricedSeconds = g.UnpricedVMs+unpriced, g.UnpricedSpotVMs+unpricedSpot, g.UnpricedSeconds+unpricedSeconds
		if currency != "" {
			g.Amounts = append(g.Amounts, ActionsSpendingAmount{currency, amount, spot, amount - spot, saved, savedVMs})
		}
		return nil
	}); err != nil {
		return out, err
	}
	byCurrency := func(a, b ActionsSpendingAmount) int { return cmp.Compare(a.Currency, b.Currency) }
	slices.SortFunc(out.Totals.Amounts, byCurrency)
	for i := range out.Buckets {
		slices.SortFunc(out.Buckets[i].Amounts, byCurrency)
	}
	slices.SortFunc(out.Unpriced, func(a, b ActionsSpendingUnpriced) int {
		return cmp.Or(cmp.Compare(a.Cloud, b.Cloud), cmp.Compare(a.Lifecycle, b.Lifecycle), cmp.Compare(a.Reason, b.Reason))
	})
	for set, list := range map[int]*[]ActionsSpendingRow{0b10111: &out.ByService, 0b11011: &out.ByType, 0b11101: &out.ByRepository} {
		for name, g := range tables[set] {
			slices.SortFunc(g.Amounts, byCurrency)
			*list = append(*list, ActionsSpendingRow{name, *g})
		}
		// Largest first. Amounts of different currencies are not compared.
		slices.SortFunc(*list, func(a, b ActionsSpendingRow) int {
			if len(a.Amounts) == 1 && len(b.Amounts) == 1 && a.Amounts[0].Currency == b.Amounts[0].Currency {
				if n := cmp.Compare(b.Amounts[0].AmountMicros, a.Amounts[0].AmountMicros); n != 0 {
					return n
				}
			}
			return cmp.Or(cmp.Compare(b.VMSeconds, a.VMSeconds), cmp.Compare(a.Name, b.Name))
		})
		if len(*list) > actionsSpendingRows {
			*list, out.Truncated = (*list)[:actionsSpendingRows], true
		}
	}
	return out, nil
}
