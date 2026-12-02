package api

import (
	"errors"
	"strings"
	"testing"
)

func TestPublicEndpointReasonIsOneBoundedLine(t *testing.T) {
	if got := publicEndpointReason("Waiting.", nil); got != "Waiting." {
		t.Fatalf("got %q", got)
	}
	got := publicEndpointReason("Waiting.", errors.New("database public endpoint port is not provisioned\non the owned ingress controller"))
	if got != "Waiting. Reason: database public endpoint port is not provisioned on the owned ingress controller." {
		t.Fatalf("got %q", got)
	}
	long := publicEndpointReason("Waiting.", errors.New(strings.Repeat("x", 1000)))
	if len(long) > 330 || !strings.HasSuffix(long, "....") {
		t.Fatalf("reason was not bounded: %d", len(long))
	}
}
