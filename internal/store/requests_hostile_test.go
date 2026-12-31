package store

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/requestlog"
)

// One record PostgreSQL cannot store must not hold back the others, the read
// position or the collector's state.
func TestSaveRequestsSkipsRecordsItCannotStore(t *testing.T) {
	db := isolatedDatabase(t)
	p := bootstrapPrincipal(t, db)
	ctx := context.Background()
	dep, err := db.Accept(ctx, p, "demo", "development", emptyTestSpec(), 0, "request-hostile-deployment")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	entry := func(i int) requestlog.Entry {
		return requestlog.Entry{ID: fmt.Sprintf("%064d", i), Timestamp: now.Add(-time.Duration(i) * time.Millisecond), ApplicationID: dep.ApplicationID, Service: "api", Method: "GET", Host: "example.test", Path: "/ok", Status: 200}
	}
	items := make([]requestlog.Entry, 600)
	for i := range items {
		items[i] = entry(i + 1)
	}
	items[10].Path = "/bad\xff"
	items[260].Path = "/nul\x00"
	items[261].Host = "bad\xc3("
	items[599].ApplicationID = "removed-while-collecting"
	cursor := now.Add(time.Second)
	if err = db.SaveRequests(ctx, items, map[string]time.Time{"pod": cursor}, "collecting", "Collecting", 1); err != nil {
		t.Fatalf("collection stopped: %v", err)
	}
	var stored int
	if err = db.Pool.QueryRow(ctx, "SELECT count(*) FROM request_entries").Scan(&stored); err != nil || stored != 596 {
		t.Fatalf("stored %d of 596 good records: %v", stored, err)
	}
	cursors, err := db.RequestCursors(ctx)
	if err != nil || !cursors["pod"].Equal(cursor) {
		t.Fatalf("the read position did not move: %v %v", cursors, err)
	}
	list, err := db.Requests(ctx, p, RequestQuery{})
	if err != nil || list.Collection.State != "limited" || list.Collection.GapCount != 5 || list.Collection.Message == "Collecting" {
		t.Fatalf("the skipped records are not reported: %+v %v", list.Collection, err)
	}
	// A failure that is not about one record must still be retried as a whole.
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err = db.SaveRequests(stopped, items[:1], map[string]time.Time{"pod": cursor.Add(time.Hour)}, "collecting", "Collecting", 0); err == nil {
		t.Fatal("a cancelled save reported success")
	}
}

// Whatever a client puts in a request, the parsed record is one PostgreSQL takes.
func TestParsedHostileRequestsAreStorable(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	items := []requestlog.Entry{}
	for i, base := range []string{"a.test/\xff\xfe", "a.test/\x00", "a.test/\x1b[2J", "a.test/\u0085", "a\xff.test/", "a%ff.test/", "a.test/" + strings.Repeat("\xff", 3000), "a.test/\xed\xa0\x80", strings.Repeat("a", 3000)} {
		line := fmt.Sprintf("%s HAKOPOD_REQUEST_V1|%d|42|G|T|HTTP/2.0|200|1|1|2|3|4|10|----|0|2|https~|default|SRV_1|%s|-|192.0.2.0", stamp, i, hex.EncodeToString([]byte(base)))
		e, err := requestlog.Parse(line, "uid", "pod")
		if err != nil {
			t.Fatalf("%q was dropped: %v", base, err)
		}
		items = append(items, e)
	}
	if err := db.SaveRequests(ctx, items, nil, "collecting", "Collecting", 0); err != nil {
		t.Fatal(err)
	}
	list, err := db.Requests(ctx, Principal{Admin: true, Permissions: []string{"admin"}}, RequestQuery{})
	if err != nil || len(list.Items) != len(items) || list.Collection.State != "collecting" || list.Collection.GapCount != 0 {
		t.Fatalf("stored %d of %d: %+v %v", len(list.Items), len(items), list.Collection, err)
	}
}
