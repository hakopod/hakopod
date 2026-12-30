-- One row per cloud VM that ran jobs for a pool, kept after its slot is
-- cleaned up. An instance has one row whoever reports it first: the launch,
-- a claimed standby or the reaper's sweep. seen_at is the last news of it, so
-- a VM that vanished while nobody looked ends there and not when it was missed.
-- There is no foreign key: a ledger row must never fail a launch. Deleting the
-- application deletes its rows.
CREATE TABLE actions_vm_usage (
 instance_id text PRIMARY KEY,
 slot_id text NOT NULL,
 application_id text NOT NULL,
 service text NOT NULL,
 capacity text NOT NULL,
 cloud text NOT NULL,
 region text NOT NULL,
 zone text NOT NULL DEFAULT '',
 instance_type text NOT NULL,
 lifecycle text NOT NULL,
 source text NOT NULL DEFAULT 'cold',
 repository text NOT NULL DEFAULT '',
 run_id bigint NOT NULL DEFAULT 0,
 -- Seen running. A launch that failed before it ran loses its row.
 ran boolean NOT NULL DEFAULT false,
 started_at timestamptz NOT NULL,
 seen_at timestamptz NOT NULL,
 ended_at timestamptz,
 end_reason text NOT NULL DEFAULT '' CHECK(end_reason IN ('','finished','interrupted','other')),
 -- The cloud took the VM back early enough not to charge for it.
 free boolean NOT NULL DEFAULT false,
 -- NULL is unknown, never zero. priced_at is NULL while a price is due: none
 -- was read yet, or the VM ended and its last hours are not in the price.
 price_per_hour numeric CHECK(price_per_hour>0),
 currency text NOT NULL DEFAULT '',
 price_source text NOT NULL DEFAULT '',
 priced_at timestamptz,
 -- Why the last try to read the missing price failed, or '' before any.
 price_error text NOT NULL DEFAULT '' CHECK(price_error IN ('','denied','unlisted','failed','no_capacity')),
 -- The on-demand list price, for on-demand VMs and to compare spot with.
 on_demand_per_hour numeric CHECK(on_demand_per_hour>0)
);
CREATE INDEX actions_vm_usage_application ON actions_vm_usage(application_id,(COALESCE(ended_at,'infinity'::timestamptz)));
CREATE INDEX actions_vm_usage_slot ON actions_vm_usage(slot_id);
CREATE INDEX actions_vm_usage_open ON actions_vm_usage(capacity) WHERE ended_at IS NULL;
CREATE INDEX actions_vm_usage_spot_price ON actions_vm_usage(capacity,region,instance_type,zone) WHERE lifecycle='spot' AND priced_at IS NULL AND cloud<>'gcp';
CREATE INDEX actions_vm_usage_on_demand_price ON actions_vm_usage(cloud,region,instance_type) WHERE on_demand_per_hour IS NULL AND cloud<>'gcp';
