package api

import (
	"fmt"
	"testing"
	"time"
)

func TestVisitorLimitStaysBoundedAndOpen(t *testing.T) {
	l := newVisitorLimit(64, 3, 1)
	for i := range 3 {
		if !l.allow("noisy") {
			t.Fatalf("request %d of the burst was refused", i)
		}
	}
	if l.allow("noisy") {
		t.Fatal("the burst has no end")
	}
	for i := range 1000 {
		if !l.allow(fmt.Sprint(i)) || len(l.buckets) > 64 {
			t.Fatalf("visitor %d: %d entries", i, len(l.buckets))
		}
	}
	// Filling the table must not give a visitor at the limit a new burst.
	for range 3 {
		l.allow("noisy again")
	}
	for i := range 1000 {
		l.allow(fmt.Sprint("crowd", i))
		if l.allow("noisy again") {
			t.Fatalf("a new burst after %d other visitors", i)
		}
	}
	l.buckets["back"] = bucket{at: time.Now().Add(-time.Second)}
	if !l.allow("back") || l.allow("back") {
		t.Fatal("waiting a second must give one request back")
	}
}

func TestStatusPageCacheIsBoundedAndForgets(t *testing.T) {
	var c statusPageCache
	_, generation := c.get("acme")
	c.put("acme", []byte("old"), generation)
	if body, _ := c.get("acme"); string(body) != "old" {
		t.Fatal(string(body))
	}
	c.clear()
	// A read that began before the change must not bring the old page back.
	c.put("acme", []byte("old"), generation)
	if body, _ := c.get("acme"); body != nil {
		t.Fatal("a changed page came back")
	}
	_, generation = c.get("acme")
	for i := range 3 * statusPagesKept {
		c.put(fmt.Sprint(i), []byte("x"), generation)
	}
	if len(c.pages) != statusPagesKept {
		t.Fatalf("%d pages kept", len(c.pages))
	}
	c.pages["late"] = renderedPage{[]byte("x"), time.Now().Add(-time.Second)}
	if body, _ := c.get("late"); body != nil {
		t.Fatal("an expired page was served")
	}
}
