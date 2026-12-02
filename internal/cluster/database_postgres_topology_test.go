package cluster

import (
	"testing"

	"github.com/hakopod/hakopod/internal/database"
)

func TestPostgresTopologyFingerprintTracksMembersAndRoles(t *testing.T) {
	primary := database.Member{Name: "database-1", UID: "uid-1", Role: "primary"}
	replica := database.Member{Name: "database-2", UID: "uid-2", Role: "replica"}
	before := postgresTopologyFingerprint([]database.Member{primary, replica})
	if len(before) != 64 {
		t.Fatalf("fingerprint %q is not a SHA-256 digest", before)
	}
	if postgresTopologyFingerprint([]database.Member{replica, primary}) != before {
		t.Fatal("member order changed the topology fingerprint")
	}
	replaced := replica
	replaced.UID = "uid-3"
	if postgresTopologyFingerprint([]database.Member{primary, replaced}) == before {
		t.Fatal("a replaced pod kept the old topology fingerprint")
	}
	promoted, demoted := replica, primary
	promoted.Role, demoted.Role = "primary", "replica"
	if postgresTopologyFingerprint([]database.Member{demoted, promoted}) == before {
		t.Fatal("a failover kept the old topology fingerprint")
	}
}
