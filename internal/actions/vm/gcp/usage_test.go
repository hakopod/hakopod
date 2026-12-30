package gcp

import (
	"context"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
)

func TestInstanceCharging(t *testing.T) {
	c, f := testClient(t)
	ctx := context.Background()
	i, err := c.Launch(ctx, vm.LaunchInput{Name: "slot1", InstanceTypes: []string{"c4a-standard-2"}, Spot: true, Tags: map[string]string{vm.TagSlot: "slot1"}})
	if err != nil {
		t.Fatal(err)
	}
	v := f.instances[i.ID]
	for status, ran := range map[string]bool{"PROVISIONING": false, "STAGING": false, "RUNNING": true, "TERMINATED": true} {
		v["status"] = status
		if s, err := c.State(ctx, i.ID); err != nil || s.Ran != ran {
			t.Fatalf("%s %+v %v", status, s, err)
		}
	}
	v["status"], v["creationTimestamp"], v["lastStartTimestamp"] = "RUNNING", "2026-03-01T01:00:00.000-08:00", "2026-03-01T10:00:00.000-08:00"
	// A standby starts for its job long after it was created, and an earlier
	// stop is not the end of this run.
	v["lastStopTimestamp"] = "2026-03-01T01:10:00.000-08:00"
	s, err := c.State(ctx, i.ID)
	if err != nil || !s.LaunchedAt.Equal(time.Date(2026, 3, 1, 18, 0, 0, 0, time.UTC)) || !s.StoppedAt.IsZero() || !s.Charged() || s.Zone == "" {
		t.Fatalf("%+v %v", s, err)
	}
	v["status"], v["lastStopTimestamp"] = "TERMINATED", "2026-03-01T10:00:40.000-08:00"
	f.preempted = []string{i.ID}
	s, err = c.State(ctx, i.ID)
	if err != nil || s.Charged() || s.StoppedAt.Sub(s.LaunchedAt) != 40*time.Second || s.FreeWithin != time.Minute {
		t.Fatalf("%+v %v", s, err)
	}
	if _, ok := any(c).(vm.Pricer); ok {
		t.Fatal("Compute Engine prices need an API the setup does not enable")
	}
}
