package miniocir_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/docker/oci"
	"github.com/docker/oci/ocimem"
	"github.com/enbu-net/miniocir"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
)

func TestPlainRegistry(t *testing.T) {
	t.Parallel()
	for _, opts := range [][]miniocir.Option{nil, {miniocir.WithTLS()}} {
		s := miniocir.RunT(t, opts...)
		r, err := remote.NewRepository("registry.example/team/app")
		if err != nil {
			t.Fatal(err)
		}
		r.Client = s.Client()
		r.PlainHTTP = len(opts) == 0
		blob := []byte("hello")
		desc := ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.FromBytes(blob), Size: int64(len(blob))}
		if err := r.Push(t.Context(), desc, bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		got, err := content.FetchAll(t.Context(), r.Blobs(), desc)
		if err != nil || string(got) != "hello" {
			t.Fatalf("fetch = %q, %v", got, err)
		}
		if _, err := s.Store().ResolveBlob(t.Context(), "team/app", oci.Digest(desc.Digest)); err != nil {
			t.Fatalf("store: %v", err)
		}
	}
}

func TestFaultDelayHonorsCancel(t *testing.T) {
	t.Parallel()
	s := miniocir.RunT(t)
	remove := s.Faults().Add(miniocir.Fault{Delay: time.Hour})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.URL()+"/v2/", nil)
	resp, err := s.Client().Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("delayed request: %v", err)
	}
	remove()
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL()+"/v2/", nil)
	resp, err = s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %s", resp.Status)
	}
}

func TestFaultTimes(t *testing.T) {
	t.Parallel()
	s := miniocir.RunT(t)
	s.Faults().Add(miniocir.Fault{Status: http.StatusServiceUnavailable, Times: 2})
	got := make([]int, 0, 3)
	for range 3 {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL()+"/v2/", nil)
		resp, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		got = append(got, resp.StatusCode)
	}
	if got[0] != 503 || got[1] != 503 || got[2] != 200 {
		t.Fatalf("statuses = %v", got)
	}
}

func TestWithStore(t *testing.T) {
	t.Parallel()
	store := ocimem.NewWithConfig(&ocimem.Config{ImmutableTags: true})
	s := miniocir.RunT(t, miniocir.WithStore(store))
	if s.Store() != store {
		t.Fatal("Store is not the store given")
	}
}
