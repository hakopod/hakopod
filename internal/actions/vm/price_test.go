package vm

import (
	"errors"
	"testing"
	"time"
)

func TestPriceAverage(t *testing.T) {
	at := func(hour, minute int) time.Time { return time.Date(2026, 3, 1, hour, minute, 0, 0, time.UTC) }
	point := func(when time.Time, price string) PricePoint {
		t.Helper()
		v, err := NewPrice(when, price)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Newest first, as EC2 answers. The change at 10:20 counts from 11:00.
	history := Prices{Points: []PricePoint{point(at(10, 20), "0.0800"), point(at(4, 0), "0.0400")}}
	for _, v := range []struct {
		from, to time.Time
		want     string
	}{
		{at(10, 30), at(10, 45), "0.0400000000"},
		{at(10, 30), at(11, 30), "0.0600000000"},
		{at(10, 40), at(11, 10), "0.0533333333"},
		{at(11, 0), at(11, 0), "0.0800000000"},
		{at(3, 0), at(3, 30), "0.0400000000"}, // older than the history: its first price
	} {
		got, err := history.Average(v.from, v.to)
		if err != nil || got.FloatString(10) != v.want {
			t.Fatal(v, got.FloatString(10), err)
		}
	}
	if _, err := (Prices{}).Average(at(1, 0), at(2, 0)); !errors.Is(err, ErrNoPrice) {
		t.Fatal("no prices became a price", err)
	}
	for _, bad := range []string{"", "0", "-1", "free"} {
		if _, err := NewPrice(at(0, 0), bad); !errors.Is(err, ErrNoPrice) {
			t.Fatal("accepted", bad)
		}
	}
}
