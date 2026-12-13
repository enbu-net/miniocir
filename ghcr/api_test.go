package ghcr_test

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enbu-net/miniocir"
	"github.com/enbu-net/miniocir/ghcr"
	"oras.land/oras-go/v2/content"
)

func TestVersionPaging(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	for i := range 5 {
		mustPush(t, r, "v"+strconv.Itoa(i), []byte(strconv.Itoa(i)))
	}
	var page []apiVersion
	resp := f.call(t, http.MethodGet, appScope+"/versions?per_page=2&page=2", f.alice, &page)
	if len(page) != 2 || page[0].Metadata.Container.Tags[0] != "v2" {
		t.Fatalf("page 2 = %+v", page)
	}
	link := resp.header.Get("Link")
	if !strings.Contains(link, `page=3&per_page=2>; rel="next"`) || !strings.Contains(link, `page=3&per_page=2>; rel="last"`) {
		t.Errorf("Link = %q", link)
	}
	resp = f.call(t, http.MethodGet, appScope+"/versions?per_page=2&page=3", f.alice, &page)
	if len(page) != 1 || resp.header.Get("Link") != "" {
		t.Errorf("last page = %+v, Link %q", page, resp.header.Get("Link"))
	}
}

func TestTagListPaging(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	const n = 250
	for i := range n {
		mustPush(t, r, fmt.Sprintf("t%03d", i), []byte("same"))
	}
	r.TagListPageSize = 100
	var tags []string
	err := r.Tags(t.Context(), "t099", func(page []string) error {
		tags = append(tags, page...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != n-100 || tags[0] != "t100" {
		t.Fatalf("tags after t099: %d, first %q", len(tags), tags[0])
	}
	// One manifest carries every tag, so there is one version.
	if got := f.versions(t, appScope, f.alice); len(got) != 1 || len(got[0].Metadata.Container.Tags) != n {
		t.Fatalf("versions = %d", len(got))
	}
}

func TestCrossPackageMount(t *testing.T) {
	t.Parallel()
	f := setup(t)
	_, layer := mustPush(t, f.repo(t, "alice/a", alice, f.alice), "v1", []byte("shared"))
	b := f.repo(t, "alice/b", alice, f.alice)
	if err := b.Mount(t.Context(), layer, "alice/a", nil); err != nil {
		t.Fatalf("mount: %v", err)
	}
	if got, err := content.FetchAll(t.Context(), b.Blobs(), layer); err != nil || string(got) != "shared" {
		t.Fatalf("mounted blob = %q, %v", got, err)
	}

	// bob cannot read alice/a, so the registry asks for the content instead.
	bobRepo := f.repo(t, "bob/x", bob, mustToken(t, f.reg, bob, ghcr.WritePackages))
	asked := false
	err := bobRepo.Mount(t.Context(), layer, "alice/a", func() (io.ReadCloser, error) {
		asked = true
		return io.NopCloser(strings.NewReader("shared")), nil
	})
	if err != nil || !asked {
		t.Fatalf("mount without access: err %v, uploaded %v", err, asked)
	}
}

func TestDeletePackageAndRestoreWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	f := setup(t, ghcr.WithClock(func() time.Time { return now }))
	r := f.repo(t, "alice/app", alice, f.alice)
	mustPush(t, r, "v1", []byte("one"))
	mustPush(t, r, "v2", []byte("two"))

	wantStatus(t, f.call(t, http.MethodDelete, appScope, f.alice, nil), http.StatusNoContent)
	wantStatus(t, f.call(t, http.MethodGet, appScope, f.alice, nil), http.StatusNotFound)
	if _, err := r.Resolve(t.Context(), "v2"); err == nil {
		t.Fatal("tag survived package deletion")
	}
	now = now.Add(ghcr.RestoreWindow)
	wantStatus(t, f.call(t, http.MethodPost, appScope+"/restore", f.alice, nil), http.StatusNoContent)
	if got := f.versions(t, appScope, f.alice); len(got) != 2 {
		t.Fatalf("versions after restore = %+v", got)
	}

	wantStatus(t, f.call(t, http.MethodDelete, appScope, f.alice, nil), http.StatusNoContent)
	now = now.Add(ghcr.RestoreWindow + time.Second)
	wantStatus(t, f.call(t, http.MethodPost, appScope+"/restore", f.alice, nil), http.StatusNotFound)
}

func TestRestoreSkipsTagsTakenMeanwhile(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	old, _ := mustPush(t, r, "v1", []byte("one"))
	mustPush(t, r, "keep", []byte("keep"))
	id := f.versions(t, appScope, f.alice)[1].ID
	wantStatus(t, f.call(t, http.MethodDelete, appScope+"/versions/"+itoa(id), f.alice, nil), http.StatusNoContent)
	newer, _ := mustPush(t, r, "v1", []byte("two"))
	wantStatus(t, f.call(t, http.MethodPost, appScope+"/versions/"+itoa(id)+"/restore", f.alice, nil), http.StatusNoContent)
	if desc, err := r.Resolve(t.Context(), "v1"); err != nil || desc.Digest != newer.Digest {
		t.Fatalf("v1 = %v, %v", desc.Digest, err)
	}
	if _, err := r.Resolve(t.Context(), old.Digest.String()); err != nil {
		t.Fatalf("restored manifest: %v", err)
	}
}

func TestAPIAuthentication(t *testing.T) {
	t.Parallel()
	f := setup(t)
	mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("one"))
	wantStatus(t, f.call(t, http.MethodGet, appScope, "", nil), http.StatusUnauthorized)
	wantStatus(t, f.call(t, http.MethodGet, appScope, "ghp_unknown", nil), http.StatusUnauthorized)
	wantStatus(t, f.call(t, http.MethodGet, appScope, mustToken(t, f.reg, bob, ghcr.ReadPackages), nil), http.StatusNotFound)
	var self struct{ Login string }
	f.call(t, http.MethodGet, "/user", f.alice, &self)
	if self.Login != alice {
		t.Errorf("login = %q", self.Login)
	}
	wantStatus(t, f.call(t, http.MethodGet, "/user/packages/container/app", f.alice, nil), http.StatusOK)
}

func TestRateLimitFault(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	f.srv.Faults().Add(miniocir.Fault{
		Match:  func(req *http.Request) bool { return req.Method == http.MethodPut },
		Status: http.StatusTooManyRequests,
		Times:  1,
	})
	if _, _, err := push(t.Context(), r, "v1", []byte("one")); err == nil {
		t.Fatal("push passed a rate limit")
	}
	mustPush(t, r, "v1", []byte("one"))
}
