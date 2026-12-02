package cluster

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	utilexec "k8s.io/client-go/util/exec"
)

func TestDatabaseExecErrorSaysHowTheCommandEnded(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	exited := utilexec.CodeExitError{Err: errors.New("command terminated with exit code 1"), Code: 1}
	for _, item := range []struct {
		ctx    context.Context
		err    error
		stderr string
		want   string
	}{
		{expired, errors.New("stream closed"), "", "database command timed out"},
		{context.Background(), exited, "pg_restore: error: row 7 password=synthetic", "database command exited with an error"},
		{context.Background(), exited, "pg_restore: error: could not read from input file: end of file", "database command exited with an error: its input ended early"},
		{context.Background(), exited, "pg_restore: error: could not find block ID 4242 in archive", "database command exited with an error: the archive could not be read in order from a stream"},
		{context.Background(), errors.New("error reading from error stream: EOF password=synthetic"), "", "database command stream was interrupted"},
	} {
		got := databaseExecError(item.ctx, item.err, item.stderr).Error()
		if got != item.want || strings.Contains(got, "synthetic") {
			t.Fatalf("got %q, want %q", got, item.want)
		}
	}
}

func TestDatabaseTailWriterKeepsOnlyTheEnd(t *testing.T) {
	w := &databaseTailWriter{limit: 8}
	for _, part := range []string{"0123", "4567", "89ab"} {
		if n, err := w.Write([]byte(part)); n != 4 || err != nil {
			t.Fatal("tail writer refused input")
		}
	}
	if w.String() != "456789ab" {
		t.Fatalf("got %q", w.String())
	}
}
