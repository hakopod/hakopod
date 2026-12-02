package cluster

import (
	"context"
	"errors"
	"testing"
	"time"

	utilexec "k8s.io/client-go/util/exec"
)

func TestDatabaseExecErrorSaysHowTheCommandEnded(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, item := range []struct {
		ctx  context.Context
		err  error
		want string
	}{
		{expired, errors.New("stream closed"), "database command timed out"},
		{context.Background(), utilexec.CodeExitError{Err: errors.New("command terminated with exit code 1"), Code: 1}, "database command exited with an error"},
		{context.Background(), errors.New("error reading from error stream: EOF password=synthetic"), "database command stream was interrupted"},
	} {
		if got := databaseExecError(item.ctx, item.err).Error(); got != item.want {
			t.Fatalf("got %q, want %q", got, item.want)
		}
	}
}
