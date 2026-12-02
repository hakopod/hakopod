package cluster

import (
	"context"
	"errors"
	"os/exec"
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

func TestPostgresPublicEndpointProbeNamesTheFailedStage(t *testing.T) {
	if err := exec.Command("sh", "-n", "-c", postgresPublicEndpointTLSProbe).Run(); err != nil {
		t.Fatalf("probe script does not parse: %v", err)
	}
	for code, want := range map[int]string{10: "verify-full connection", 11: "expected primary or replica role", 12: "accepted a plaintext", 13: "did not verify for the public hostname"} {
		err := databaseExecError(context.Background(), utilexec.CodeExitError{Err: errors.New("exit"), Code: code}, "password=synthetic")
		if err.Error() != "database command exited with an error" {
			t.Fatalf("exit error text changed: %q", err)
		}
		if got := postgresPublicEndpointTLSStage(err); !strings.Contains(got, want) || strings.Contains(got, "synthetic") {
			t.Fatalf("code %d: got %q", code, got)
		}
	}
	if got := postgresPublicEndpointTLSStage(errors.New("database command timed out")); got != "database command timed out" {
		t.Fatalf("non-exit error was not kept: %q", got)
	}
}

func TestDatabaseCompletionScriptReportsStatusAndBytes(t *testing.T) {
	for _, item := range []struct {
		command []string
		stdout  string
		record  string
		code    int
	}{
		{[]string{"printf", "abcdef"}, "abcdef", "hakopod-complete status=0 bytes=6", 0},
		{[]string{"sh", "-c", "printf abc; exit 3"}, "abc", "hakopod-complete status=3 bytes=3", 3},
	} {
		cmd := exec.Command("sh", append([]string{"-c", databaseCompletionScript, "hakopod-complete"}, item.command...)...)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if stdout.String() != item.stdout || strings.TrimSpace(stderr.String()) != item.record || code != item.code {
			t.Fatalf("stdout %q stderr %q code %d", stdout.String(), stderr.String(), code)
		}
	}
}

func TestDatabaseCompletionRequiresTheCommandsOwnRecord(t *testing.T) {
	if err := databaseCompletion("pg_dump: warning\nhakopod-complete status=0 bytes=1024\n", 1024); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		stderr   string
		received int64
		want     string
	}{
		{"", 1024, "ended before the command confirmed completion"},
		{"hakopod-complete status=0 bytes=2048", 1024, "cut short: 1024 of 2048 bytes"},
		{"hakopod-complete status=1 bytes=10", 10, "exited with an error"},
	} {
		if err := databaseCompletion(item.stderr, item.received); err == nil || !strings.Contains(err.Error(), item.want) {
			t.Fatalf("%q: got %v", item.stderr, err)
		}
	}
}
