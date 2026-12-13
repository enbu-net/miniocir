package miniocir_test

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/docker/oci"
	"github.com/enbu-net/miniocir"
	"github.com/opencontainers/go-digest"
)

// get sends GET path and returns the status, or 0 when the connection broke.
func get(t *testing.T, s *miniocir.Server, path string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func statuses(t *testing.T, seed uint64) []int {
	t.Helper()
	s := miniocir.RunT(t, miniocir.WithSeed(seed))
	s.Faults().Add(miniocir.Fault{Probability: 0.3, Status: http.StatusBadGateway})
	out := make([]int, 0, 100)
	for range 100 {
		out = append(out, get(t, s, "/v2/"))
	}
	return out
}

func TestProbabilityReplaysWithSeed(t *testing.T) {
	t.Parallel()
	a, b := statuses(t, 7), statuses(t, 7)
	if !slices.Equal(a, b) {
		t.Fatal("the same seed gave different schedules")
	}
	failed := 0
	for _, s := range a {
		if s == http.StatusBadGateway {
			failed++
		}
	}
	if failed < 15 || failed > 45 {
		t.Fatalf("%d of 100 failed at probability 0.3", failed)
	}
	if slices.Equal(a, statuses(t, 8)) {
		t.Error("another seed gave the same schedule")
	}
}

func TestDropBreaksTheConnection(t *testing.T) {
	t.Parallel()
	s := miniocir.RunT(t)
	s.Faults().Add(miniocir.Fault{Drop: true, Times: 1})
	if got := get(t, s, "/v2/"); got != 0 {
		t.Fatalf("dropped request answered %d", got)
	}
	if got := get(t, s, "/v2/"); got != http.StatusOK {
		t.Fatalf("after the drop: %d", got)
	}
}

func TestFaultsStack(t *testing.T) {
	t.Parallel()
	s := miniocir.RunT(t)
	s.Faults().Add(miniocir.Fault{Delay: 100 * time.Millisecond, Jitter: 50 * time.Millisecond})
	s.Faults().Add(miniocir.Fault{Status: http.StatusServiceUnavailable})
	start := time.Now()
	if got := get(t, s, "/v2/"); got != http.StatusServiceUnavailable {
		t.Fatalf("status %d", got)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("answered after %v, before the latency", d)
	}
}

func TestBandwidth(t *testing.T) {
	t.Parallel()
	s := miniocir.RunT(t)
	payload := bytes.Repeat([]byte("x"), 3_000)
	desc := oci.Descriptor{MediaType: "application/octet-stream", Digest: oci.Digest(digest.FromBytes(payload)), Size: int64(len(payload))}
	if _, err := s.Store().PushBlob(t.Context(), "team/app", desc, bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	s.Faults().Add(miniocir.Fault{Bandwidth: 10_000})
	start := time.Now()
	if got := get(t, s, "/v2/team/app/blobs/"+desc.Digest.String()); got != http.StatusOK {
		t.Fatalf("status %d", got)
	}
	// 3 kB at 10 kB/s takes about 300 ms.
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Fatalf("3 kB at 10 kB/s took %v", d)
	}
}
