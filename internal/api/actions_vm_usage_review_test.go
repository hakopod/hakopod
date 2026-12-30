package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
	"github.com/hakopod/hakopod/internal/store"
)

func usageVM(p store.ActionsPool, id, state string, launched time.Time) *vm.Instance {
	return &vm.Instance{ID: id, Type: "c7i.xlarge", Lifecycle: "spot", State: state, LaunchedAt: launched, Zone: "eu-central-1a", Tags: map[string]string{
		vm.TagInstallation: "inst", vm.TagCapacity: "aws-spot", vm.TagPool: p.ApplicationID + "/" + p.Service, vm.TagSlot: store.NewID()}}
}

// A machine the cloud never got running is not charged and leaves no row.
func TestActionsVMUsageLeavesOutVMsThatNeverRan(t *testing.T) {
	s, _, cloud, p, c := usageHarness(t)
	ctx, target := context.Background(), actionsTarget(p)
	now := time.Now()
	sweep := func() map[string]usageRow {
		t.Helper()
		if err := s.reapActionsCapacity(ctx, c, time.Now()); err != nil {
			t.Fatal(err)
		}
		return usageRows(t, s.Store)
	}
	// A create that is still waiting for room, such as Azure's, while its slot
	// has no instance yet.
	if err := s.reconcileActionsPool(ctx, target, p); err != nil {
		t.Fatal(err)
	}
	i := cloud.instances["i-1"]
	slot := i.Tags[vm.TagSlot]
	if _, err := s.Store.Pool.Exec(ctx, `WITH u AS (DELETE FROM actions_vm_usage) UPDATE actions_slots SET instance_id='' WHERE id=$1`, slot); err != nil {
		t.Fatal(err)
	}
	i.State, i.LaunchedAt, i.Zone = "pending", now.Add(-4*time.Minute), "eu-central-1a"
	if rows := sweep(); len(rows) != 0 {
		t.Fatalf("a VM without room was counted: %+v", rows)
	}
	// The slot adopts it: its launch response was lost. It counts once it runs.
	if phase, err := s.slotRuntime(p.Config).ActionsPodPhase(ctx, target, slot); err != nil || phase != "Pending" {
		t.Fatal(phase, err)
	}
	if rows := sweep(); len(rows) != 0 {
		t.Fatalf("a pending VM was counted: %+v", rows)
	}
	i.State = "running"
	if rows := sweep(); len(rows) != 1 || rows["i-1"].End != nil || !near(rows["i-1"].Start, i.LaunchedAt) {
		t.Fatalf("a lost launch was not picked up: %+v", rows)
	}
	// Creates that failed for want of room: seen pending or not at all before.
	failed := usageVM(p, "i-failed", "terminated", now.Add(-3*time.Minute))
	failed.StateReason, failed.StoppedAt = "Server.InsufficientInstanceCapacity", now.Add(-time.Minute)
	stray := usageVM(p, "i-stray", "pending", now.Add(-3*time.Minute))
	cloud.instances["i-failed"], cloud.instances["i-stray"] = failed, stray
	for range 2 { // the reaper ends the stray one, then sees it ended
		if rows := sweep(); len(rows) != 1 {
			t.Fatalf("a failed create was counted: %+v", rows)
		}
	}
	// A launch that answered and then failed takes its row back.
	if err := s.Store.RecordActionsInstance(ctx, slot, "i-refused", "c7i.xlarge", "spot", "cold"); err != nil {
		t.Fatal(err)
	}
	if rows := usageRows(t, s.Store); len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	refused := usageVM(p, "i-refused", "terminated", now)
	refused.StateReason = "Server.InsufficientInstanceCapacity"
	cloud.instances["i-refused"] = refused
	if rows := sweep(); len(rows) != 1 || rows["i-1"].ID == "" {
		t.Fatalf("a launch that failed stayed: %+v", rows)
	}
}

// failingClaim refuses to start a standby.
type failingClaim struct{ *vmFake }

func (f failingClaim) Claim(context.Context, string, string, map[string]string) error {
	return errors.New("InsufficientInstanceCapacity")
}

func TestActionsVMUsageLeavesOutAStandbyThatDidNotStart(t *testing.T) {
	s, _, cloud, p, c := usageHarness(t)
	ctx := context.Background()
	if _, err := s.Store.Pool.Exec(ctx, `UPDATE installation_settings SET value=jsonb_set(value,'{capacities,0,warm_pool}','1') WHERE name='actions_capacity'`); err != nil {
		t.Fatal(err)
	}
	s.actionsVMClient = func(context.Context, store.ActionsCapacity, string) (vm.Provider, error) {
		return failingClaim{cloud}, nil
	}
	prepared := time.Now().Add(-48 * time.Hour)
	cloud.instances["i-warm"] = &vm.Instance{ID: "i-warm", Type: "c7i.xlarge", Lifecycle: "on-demand", State: "stopped", LaunchedAt: prepared, StoppedAt: prepared.Add(5 * time.Minute),
		Tags: map[string]string{vm.TagInstallation: "inst", vm.TagCapacity: "aws-spot", vm.TagPoolState: "standby", vm.TagImage: "ami-runson"}}
	if err := s.reconcileActionsPool(ctx, actionsTarget(p), p); err == nil || !slices.Contains(cloud.terminated, "i-warm") {
		t.Fatal("claim did not fail", err)
	}
	if rows := usageRows(t, s.Store); len(rows) != 0 {
		t.Fatalf("a standby that did not start was counted: %+v", rows)
	}
	// One that still shows its stop from before the claim, long after it.
	stuck := usageVM(p, "i-stuck", "stopped", prepared)
	stuck.Tags[vm.TagPoolState], stuck.StoppedAt = "claimed", prepared.Add(5*time.Minute)
	for range 2 {
		s.sweepActionsVMUsage(ctx, c, time.Now(), []vm.Instance{*stuck})
		if rows := usageRows(t, s.Store); len(rows) != 0 {
			t.Fatalf("a standby that did not start was counted: %+v", rows)
		}
	}
}

func TestSpendingDaysWhereMidnightIsSkipped(t *testing.T) {
	for _, v := range []struct{ zone, day, first string }{
		{"America/Santiago", "2026-09-06", "2026-09-06T01:00:00-03:00"}, // 00:00 becomes 01:00
		{"America/Havana", "2026-03-08", "2026-03-08T01:00:00-04:00"},
		{"America/Santiago", "2026-04-05", "2026-04-05T00:00:00-04:00"}, // 24:00 becomes 23:00
		{"America/Havana", "2026-11-01", "2026-11-01T00:00:00-04:00"},   // midnight comes twice
		{"Africa/Cairo", "2026-04-24", "2026-04-24T01:00:00+03:00"},
		{"Asia/Beirut", "2026-03-29", "2026-03-29T01:00:00+03:00"},
		{"Europe/Berlin", "2026-03-29", "2026-03-29T00:00:00+01:00"},
	} {
		location, err := time.LoadLocation(v.zone)
		if err != nil {
			t.Fatal(err)
		}
		day, _ := time.Parse(time.DateOnly, v.day)
		from := time.Date(day.Year(), day.Month(), day.Day()-2, 12, 0, 0, 0, location)
		edges := spendingEdges(from, from.AddDate(0, 0, 4), location, "day")
		days := []string{}
		for _, e := range edges[:len(edges)-1] {
			days = append(days, e.In(location).Format(time.DateOnly))
		}
		if len(days) != 5 || !slices.IsSorted(days) || len(slices.Compact(slices.Clone(days))) != 5 || edges[2].In(location).Format(time.RFC3339) != v.first {
			t.Errorf("%s: days %v, %s begins at %s, want %s", v.zone, days, v.day, edges[2].In(location).Format(time.RFC3339), v.first)
		}
		// The default range begins at the same instant.
		start, _, _, _, err := spendingRange("", from.AddDate(0, 0, 31).Format(time.RFC3339), v.zone, "", from)
		if want := edges[2]; err != nil || !start.Equal(want) {
			t.Errorf("%s: default range starts at %s, want %s (%v)", v.zone, start.In(location), want.In(location), err)
		}
	}
}

func TestActionsVMUsageKeepsTheFirstEnd(t *testing.T) {
	s, _, _, p, c := usageHarness(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	look := func(ago time.Duration, change func(*vm.Instance)) usageRow {
		t.Helper()
		i := usageVM(p, "i-1", "running", now.Add(-40*time.Minute))
		i.Tags[vm.TagSlot] = "slot"
		change(i)
		s.observeActionsVMs(ctx, c, now.Add(-ago), []vm.Instance{*i}, "finished")
		return usageRows(t, s.Store)["i-1"]
	}
	look(30*time.Minute, func(i *vm.Instance) { i.Ran = true })
	stopped := look(20*time.Minute, func(i *vm.Instance) { i.State, i.StoppedAt, i.Ran = "stopped", now.Add(-20*time.Minute), true })
	if stopped.End == nil || !stopped.End.Equal(now.Add(-20*time.Minute)) {
		t.Fatalf("%+v", stopped)
	}
	// Deleting the stopped machine later is a new state change in the cloud.
	if v := look(5*time.Minute, func(i *vm.Instance) { i.State, i.StoppedAt, i.Ran = "terminated", now.Add(-6*time.Minute), true }); !v.End.Equal(*stopped.End) {
		t.Fatalf("the end moved from %s to %s", stopped.End, v.End)
	}
	// EC2 says only later that it took the VM back, which makes it free.
	v := look(4*time.Minute, func(i *vm.Instance) {
		i.State, i.StoppedAt, i.StateReason, i.FreeWithin, i.Ran = "terminated", now.Add(-20*time.Minute), "Server.SpotInstanceTermination", time.Hour, true
	})
	if v.Reason != "interrupted" || !v.Free {
		t.Fatalf("%+v", v)
	}
	// An end that was only estimated gives way to the cloud's own time.
	if _, err := s.Store.Pool.Exec(ctx, `UPDATE actions_vm_usage SET ended_at=NULL,end_reason='',free=false,seen_at=$1`, now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.CloseVanishedActionsVMs(ctx, c.Name, now.Add(-10*time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	if v = look(3*time.Minute, func(i *vm.Instance) { i.State, i.StoppedAt, i.Ran = "terminated", now.Add(-12*time.Minute), true }); !v.End.Equal(now.Add(-12 * time.Minute)) {
		t.Fatalf("estimated end kept: %+v", v)
	}
}

// A spot VM Hakopod ended while EC2 was already taking it back is free, also
// when the interruption is on record first and the reason for it later.
func TestActionsVMUsageBecomesFreeLater(t *testing.T) {
	s, _, _, p, c := usageHarness(t)
	ctx := context.Background()
	now := time.Now()
	i := usageVM(p, "i-1", "terminated", now.Add(-30*time.Minute))
	i.StoppedAt, i.StateReason, i.Ran = now.Add(-10*time.Minute), "Server.SpotInstanceTermination", true
	for _, within := range []time.Duration{0, time.Hour, 0} {
		i.FreeWithin = within
		s.observeActionsVMs(ctx, c, time.Now(), []vm.Instance{*i}, "finished")
	}
	if v := usageRows(t, s.Store)["i-1"]; !v.Free || v.Reason != "interrupted" {
		t.Fatalf("%+v", v)
	}
}

func TestActionsVMUsageOverlappingListings(t *testing.T) {
	s, _, _, p, c := usageHarness(t)
	ctx := context.Background()
	list := []vm.Instance{}
	for n := range 60 {
		i := usageVM(p, fmt.Sprintf("i-%03d", n), "running", time.Now().Add(-time.Hour))
		i.Ran = true
		list = append(list, *i)
	}
	s.observeActionsVMs(ctx, c, time.Now(), list, "finished")
	seen := []store.ActionsVMObservation{}
	for _, i := range list {
		seen = append(seen, store.ActionsVMObservation{InstanceID: i.ID, SlotID: "s", ApplicationID: p.ApplicationID, Service: p.Service, Capacity: c.Name, Cloud: "aws", Region: c.Region,
			Zone: i.Zone, InstanceType: i.Type, Lifecycle: "spot", Source: "cold", LaunchedAt: &i.LaunchedAt, Charged: true, Ran: true, Reason: "finished"})
	}
	reversed := slices.Clone(seen)
	slices.Reverse(reversed)
	var wait sync.WaitGroup
	failures := make(chan error, 4)
	for n := range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range 15 {
				if err := s.Store.ObserveActionsVMs(ctx, time.Now(), [][]store.ActionsVMObservation{seen, reversed}[n%2]); err != nil {
					failures <- err
					return
				}
			}
		}()
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
}

// Between a claim and its start, a standby still shows the start it was
// prepared with, days ago.
func TestReapReasonOfAClaimedStandby(t *testing.T) {
	now := time.Now()
	reserved := now.Add(-time.Minute)
	i := vm.Instance{ID: "i-1", State: "stopped", LaunchedAt: now.Add(-72 * time.Hour), Tags: map[string]string{vm.TagSlot: "slot", vm.TagPoolState: "claimed"}}
	slot := store.ActionsVMSlot{ActionsSlot: store.ActionsSlot{ID: "slot", InstanceID: "i-1", InstanceSource: "standby", InstanceReservedAt: &reserved}}
	if reason := reapReason(i, map[string]store.ActionsVMSlot{"slot": slot}, now); reason != "" {
		t.Fatal("reaped a standby that was just claimed:", reason)
	}
	reserved = now.Add(-4 * time.Minute)
	if reason := reapReason(i, map[string]store.ActionsVMSlot{"slot": slot}, now); reason != "timed out" {
		t.Fatal("a standby that never started was kept:", reason)
	}
}

func TestActionsSpendingSaysWhyAPriceIsMissing(t *testing.T) {
	s, _, cloud, p, c := usageHarness(t)
	ctx := context.Background()
	fake := &pricedFake{vmFake: cloud, spotErr: errors.New("timeout"), onDemandErr: errors.New("timeout"), spot: "0.07", onDemand: "0.2"}
	s.actionsVMClient = func(context.Context, store.ActionsCapacity, string) (vm.Provider, error) { return fake, nil }
	now := time.Now()
	add := func(id, cloud, capacity, zone, kind string, start time.Time) {
		t.Helper()
		if _, err := s.Store.Pool.Exec(ctx, `INSERT INTO actions_vm_usage(instance_id,slot_id,application_id,service,capacity,cloud,region,zone,instance_type,lifecycle,started_at,seen_at,ended_at)
 VALUES($1,'s',$2,'runner',$3,$4,'eu-central-1',$5,'c7i.xlarge',$6,$7,$8,$8)`, id, p.ApplicationID, capacity, cloud, zone, kind, start, start.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	reasons := func() map[string]any {
		t.Helper()
		got, err := s.Store.ActionsSpending(ctx, p.ApplicationID, "", []time.Time{now.AddDate(0, 0, -99), now})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(got.Unpriced)
		rows := []map[string]any{}
		_ = json.Unmarshal(raw, &rows)
		out := map[string]any{}
		for _, v := range rows {
			out[fmt.Sprint(v["cloud"], " ", v["lifecycle"], " ", v["reason"])] = v["vms"]
		}
		return out
	}
	add("fresh", "aws", c.Name, "eu-central-1a", "spot", now.Add(-2*time.Hour))
	add("full", "aws", c.Name, "eu-central-1a", "on-demand", now.Add(-2*time.Hour))
	add("no-zone", "aws", c.Name, "", "spot", now.Add(-2*time.Hour))
	add("old", "aws", c.Name, "eu-central-1a", "spot", now.AddDate(0, 0, -95))
	add("elsewhere", "aws", "removed", "eu-central-1a", "spot", now.Add(-2*time.Hour))
	add("google", "gcp", c.Name, "eu-central-1a", "spot", now.Add(-2*time.Hour))
	want := func(want ...string) {
		t.Helper()
		got := reasons()
		for _, v := range want {
			if got[v] == nil {
				t.Errorf("missing %q in %v", v, got)
			}
		}
		if len(got) != len(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	// Nothing was tried yet: no permission is to blame.
	want("aws spot pending", "aws on-demand pending", "aws spot expired", "gcp spot unsupported")
	cache := &actionsVMPrices{entries: map[string]*actionsVMPrice{}}
	s.priceActionsVMs(ctx, cache, now)
	want("aws spot failed", "aws on-demand failed", "aws spot no_capacity", "aws spot expired", "gcp spot unsupported")
	fake.spotErr, fake.onDemandErr = vm.ErrNoPrice, fmt.Errorf("%w: AccessDeniedException", vm.ErrPriceDenied)
	s.priceActionsVMs(ctx, cache, now.Add(5*time.Minute))
	want("aws spot unlisted", "aws on-demand denied", "aws spot no_capacity", "aws spot expired", "gcp spot unsupported")
	fake.spotErr, fake.onDemandErr = nil, nil
	s.priceActionsVMs(ctx, cache, now.Add(3*time.Hour))
	want("aws spot no_capacity", "aws spot expired", "gcp spot unsupported")
	if strings.Contains(fmt.Sprint(reasons()), "pending") {
		t.Error("still pending")
	}
}

func TestSpendingWeeks(t *testing.T) {
	location, _ := time.LoadLocation("America/Santiago")
	from := time.Date(2026, 8, 26, 0, 0, 0, 0, location) // a Wednesday
	edges := spendingEdges(from, from.AddDate(0, 0, 21), location, "week")
	got := []string{}
	for _, e := range edges {
		got = append(got, e.In(location).Format("Mon 2006-01-02 15"))
	}
	if fmt.Sprint(got) != "[Wed 2026-08-26 00 Mon 2026-08-31 00 Mon 2026-09-07 00 Mon 2026-09-14 00 Wed 2026-09-16 00]" {
		t.Fatal(got)
	}
	if _, _, _, group, err := spendingRange("", "", "", "week", from); err != nil || group != "week" {
		t.Fatal(group, err)
	}
}
