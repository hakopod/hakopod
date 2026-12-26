package cluster

import (
	"slices"
	"testing"
)

func TestRedisStreamCommandAlwaysNamesItsSourceAddress(t *testing.T) {
	for _, test := range []struct{ host, podIP, source string }{
		{"127.0.0.1", "10.42.0.9", "127.0.0.1"},
		{"127.0.0.1", "", "127.0.0.1"},
		{"10.42.0.9", "10.42.0.9", "10.42.0.9"},
		{"database-0.database-headless.hdb-1.svc", "10.42.0.9", "10.42.0.9"},
	} {
		command, err := redisStreamCommand(test.host, test.podIP)
		if err != nil || !slices.Equal(command, []string{"nc", "-s", test.source, test.host, "6379"}) {
			t.Errorf("%q from pod %q: %v %v", test.host, test.podIP, command, err)
		}
	}
	for _, podIP := range []string{"", "not-an-address"} {
		if command, err := redisStreamCommand("database.hdb-1.svc", podIP); err == nil {
			t.Errorf("pod address %q was accepted: %v", podIP, command)
		}
	}
}
