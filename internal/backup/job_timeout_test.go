package backup

import (
	"context"
	"testing"
	"time"
)

func TestJobTimeoutScalesRestoresWithTheirArchive(t *testing.T) {
	repo := &testRepository{}
	s := &Service{Repo: repo}
	for _, item := range []struct {
		kind  string
		bytes int64
		limit time.Duration
		want  time.Duration
	}{
		{"backup", 4 << 30, 0, 30 * time.Minute},
		{"restore", 100 << 20, 0, 30 * time.Minute},
		{"restore", 1310 << 20, 0, 30 * time.Minute},
		{"restore", 4 << 30, 0, 50 * time.Minute},
		{"restore", 64 << 30, 0, 6 * time.Hour},
		{"restore", 4 << 30, 2 * time.Hour, 2 * time.Hour},
		{"restore", 64 << 30, 8 * time.Hour, 8 * time.Hour},
	} {
		repo.artifact = Artifact{Bytes: item.bytes}
		s.Timeout = item.limit
		if got := s.jobTimeout(context.Background(), Job{Kind: item.kind, ArtifactID: "artifact"}); got != item.want {
			t.Fatalf("%s of %d bytes with limit %s: got %s, want %s", item.kind, item.bytes, item.limit, got, item.want)
		}
	}
}
