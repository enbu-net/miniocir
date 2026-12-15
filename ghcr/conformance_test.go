package ghcr_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/oci"
	"github.com/enbu-net/miniocir"
	"github.com/enbu-net/miniocir/ghcr"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote"
)

const (
	appRepo      = "alice/app"
	appTagList   = "https://" + host + "/v2/" + appRepo + "/tags/list"
	appManifests = "https://" + host + "/v2/" + appRepo + "/manifests/"
)

func TestPublicPullChallengesThenAcceptsAnonymousBearer(t *testing.T) {
	t.Parallel()
	f := setup(t)
	mustPush(t, f.repo(t, appRepo, alice, f.alice), "v1", []byte("public"))
	if err := f.reg.SetVisibility(appRepo, ghcr.Public); err != nil {
		t.Fatal(err)
	}
	resp, _ := readOCI(t, f.srv.Client(), http.MethodGet, appTagList, "")
	const want = `Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:alice/app:pull"`
	if got := resp.header.Get("WWW-Authenticate"); resp.status != http.StatusUnauthorized || got != want {
		t.Fatalf("unauthenticated tags: status %d, challenge %q, want 401 and %q", resp.status, got, want)
	}
	r := f.repo(t, appRepo, "", "")
	var tags []string
	if err := r.Tags(t.Context(), "", func(page []string) error {
		tags = append(tags, page...)
		return nil
	}); err != nil || len(tags) != 1 || tags[0] != "v1" {
		t.Fatalf("anonymous Bearer tags: %v, %v", tags, err)
	}
	got := f.call(t, http.MethodGet, appScope+"/versions", "", nil)
	wantStatus(t, got, http.StatusUnauthorized)
}

func TestManifestIndexAcceptMismatch(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, appRepo, alice, f.alice)
	child, _ := mustPush(t, r, "child", []byte("layer"))
	const indexTag = "oci-index"
	pushIndex(t, r, indexTag, child)
	f.srv.Faults().Add(miniocir.Fault{
		Match:  func(req *http.Request) bool { return req.URL.Path == "/v2/"+appRepo+"/manifests/unavailable" },
		Status: http.StatusNotAcceptable,
		Body:   []byte("fixture fault"),
	})
	tests := []struct {
		name, ref, method, accept, contains string
		status                              int
	}{
		{"index-mismatch", indexTag, http.MethodGet, oci.MediaTypeDockerManifest, "OCI index found, but Accept header does not support OCI indexes", http.StatusNotFound},
		{"index-head-mismatch", indexTag, http.MethodHead, oci.MediaTypeDockerManifest, "", http.StatusNotFound},
		{"index-matches", indexTag, http.MethodGet, ocispec.MediaTypeImageIndex, "", http.StatusOK},
		{"manifest-mismatch-unchanged", "child", http.MethodGet, ocispec.MediaTypeImageIndex, "UNSUPPORTED", http.StatusNotAcceptable},
		{"missing-unchanged", "missing", http.MethodGet, oci.MediaTypeDockerManifest, "MANIFEST_UNKNOWN", http.StatusNotFound},
		{"fault-unchanged", "unavailable", http.MethodGet, oci.MediaTypeDockerManifest, "fixture fault", http.StatusNotAcceptable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, body := readOCI(t, r.Client, tc.method, appManifests+tc.ref, tc.accept)
			if resp.status != tc.status || !strings.Contains(body, tc.contains) {
				t.Fatalf("status %d, body %q; want %d and body containing %q", resp.status, body, tc.status, tc.contains)
			}
			if tc.status == http.StatusOK && (resp.header.Get("Docker-Content-Digest") != digest.FromString(body).String() ||
				resp.header.Get("Content-Type") != tc.accept) {
				t.Fatalf("incorrect digest or media type: %v", resp.header)
			}
			if tc.name == "index-mismatch" && !strings.Contains(body, "MANIFEST_UNKNOWN") {
				t.Fatalf("expected MANIFEST_UNKNOWN, got %q", body)
			}
			if tc.method == http.MethodHead && body != "" {
				t.Fatalf("HEAD returned a body: %q", body)
			}
		})
	}
}

func readOCI(t *testing.T, client remote.Client, method, uri, accept string) (reply, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, uri, nil)
	if err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{status: resp.StatusCode, header: resp.Header, what: method + " " + uri}, string(body)
}
