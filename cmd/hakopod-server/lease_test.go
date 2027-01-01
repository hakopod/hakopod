package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLostLeaseIsAFailureAndShutdownIsNot(t *testing.T) {
	lost := errors.New("connection closed")
	pings := 0
	if err := watchLease(t.Context(), time.Millisecond, func(context.Context) error {
		if pings++; pings < 3 {
			return nil
		}
		return lost
	}); !errors.Is(err, lost) || pings != 3 {
		t.Errorf("a lost lease returned %v after %d pings", err, pings)
	}
	ctx, stop := context.WithCancel(t.Context())
	if err := watchLease(ctx, time.Millisecond, func(ctx context.Context) error { stop(); return ctx.Err() }); err != nil {
		t.Errorf("a shutdown during a ping returned %v", err)
	}
}
