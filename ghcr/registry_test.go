package ghcr_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/enbu-net/miniocir/ghcr"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

const appScope = "/users/alice/packages/container/app"

func TestPushCreatesVersionsAndMovesTags(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	first, _ := mustPush(t, r, "v1", []byte("one"))
	mustPush(t, r, "latest", []byte("one"))
	second, _ := mustPush(t, r, "v1", []byte("two"))

	got := f.versions(t, appScope, f.alice)
	if len(got) != 2 {
		t.Fatalf("versions = %+v, want 2", got)
	}
	// Newest first; v1 moved to the second manifest, latest stayed.
	if got[0].Name != second.Digest.String() || !slices.Equal(got[0].Metadata.Container.Tags, []string{"v1"}) {
		t.Errorf("newest = %+v", got[0])
	}
	if got[1].Name != first.Digest.String() || !slices.Equal(got[1].Metadata.Container.Tags, []string{"latest"}) {
		t.Errorf("oldest = %+v", got[1])
	}
	desc, err := r.Resolve(t.Context(), "v1")
	if err != nil || desc.Digest != second.Digest {
		t.Fatalf("resolve v1 = %v, %v", desc.Digest, err)
	}
}

func TestReadOnlyTokenCanPullButNotPush(t *testing.T) {
	t.Parallel()
	f := setup(t)
	mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("one"))
	if err := f.reg.Grant("alice/app", bob, ghcr.Read); err != nil {
		t.Fatal(err)
	}
	r := f.repo(t, "alice/app", bob, mustToken(t, f.reg, bob, ghcr.ReadPackages))
	if _, err := r.Resolve(t.Context(), "v1"); err != nil {
		t.Fatalf("read-only pull: %v", err)
	}
	_, _, err := push(t.Context(), r, "v2", []byte("two"))
	wantCode(t, err, http.StatusForbidden)

	// A write token without a write role is refused too.
	w := f.repo(t, "alice/app", bob, mustToken(t, f.reg, bob, ghcr.WritePackages))
	_, _, err = push(t.Context(), w, "v2", []byte("two"))
	wantCode(t, err, http.StatusForbidden)
}

func TestVisibility(t *testing.T) {
	t.Parallel()
	f := setup(t)
	mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("one"))
	anon := f.repo(t, "alice/app", "", "")
	_, err := anon.Resolve(t.Context(), "v1")
	wantCode(t, err, http.StatusUnauthorized)
	stranger := f.repo(t, "alice/app", bob, mustToken(t, f.reg, bob, ghcr.ReadPackages))
	_, err = stranger.Resolve(t.Context(), "v1")
	wantCode(t, err, http.StatusForbidden)

	if err := f.reg.SetVisibility("alice/app", ghcr.Public); err != nil {
		t.Fatal(err)
	}
	if _, err := anon.Resolve(t.Context(), "v1"); err != nil {
		t.Fatalf("anonymous pull of public package: %v", err)
	}
	_, _, err = push(t.Context(), anon, "v2", []byte("two"))
	wantCode(t, err, http.StatusUnauthorized)
}

func TestNoPushIntoAnotherNamespace(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "bob/app", alice, f.alice)
	_, _, err := push(t.Context(), r, "v1", []byte("one"))
	wantCode(t, err, http.StatusForbidden)
}

func TestOrgMembersCreatePackages(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.reg.AddOrg(acme)
	if err := f.reg.AddMember(acme, alice, ghcr.Member); err != nil {
		t.Fatal(err)
	}
	mustPush(t, f.repo(t, "acme/tools/app", alice, f.alice), "v1", []byte("one"))
	// The package name keeps its slash, escaped in the API path.
	got := f.versions(t, "/orgs/acme/packages/container/tools%2Fapp", f.alice)
	if len(got) != 1 {
		t.Fatalf("versions = %+v", got)
	}
	wantStatus(t, f.call(t, http.MethodGet, "/users/acme/packages/container/tools%2Fapp", f.alice, nil), http.StatusNotFound)
	var acct struct{ Type string }
	f.call(t, http.MethodGet, "/users/acme", "", &acct)
	if acct.Type != "Organization" {
		t.Errorf("type = %q", acct.Type)
	}
}

func TestOCIDeleteIsUnsupported(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	m, _ := mustPush(t, r, "v1", []byte("one"))
	wantCode(t, r.Delete(t.Context(), m), http.StatusMethodNotAllowed)
}

func TestDeleteVersionKeepsBlobsAndRestores(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	m, layer := mustPush(t, r, "v1", []byte("one"))
	mustPush(t, r, "v2", []byte("two"))
	id := f.versions(t, appScope, f.alice)[1].ID
	path := appScope + "/versions/" + itoa(id)

	wantStatus(t, f.call(t, http.MethodDelete, path, mustToken(t, f.reg, alice, ghcr.ReadPackages), nil), http.StatusForbidden)
	wantStatus(t, f.call(t, http.MethodDelete, path, f.alice, nil), http.StatusNoContent)
	if _, err := r.Resolve(t.Context(), "v1"); !errors.Is(err, errdef.ErrNotFound) {
		t.Fatalf("tag after delete: %v", err)
	}
	if _, err := r.Resolve(t.Context(), m.Digest.String()); !errors.Is(err, errdef.ErrNotFound) {
		t.Fatalf("manifest after delete: %v", err)
	}
	if got, err := content.FetchAll(t.Context(), r.Blobs(), layer); err != nil || string(got) != "one" {
		t.Fatalf("blob after delete = %q, %v", got, err)
	}

	// The last version can only go with its package.
	last := appScope + "/versions/" + itoa(f.versions(t, appScope, f.alice)[0].ID)
	wantStatus(t, f.call(t, http.MethodDelete, last, f.alice, nil), http.StatusBadRequest)

	wantStatus(t, f.call(t, http.MethodPost, path+"/restore", f.alice, nil), http.StatusNoContent)
	if desc, err := r.Resolve(t.Context(), "v1"); err != nil || desc.Digest != m.Digest {
		t.Fatalf("v1 after restore = %v, %v", desc.Digest, err)
	}
}

func wantCode(t *testing.T, err error, status int) {
	t.Helper()
	var resp *errcode.ErrorResponse
	if !errors.As(err, &resp) || resp.StatusCode != status {
		t.Fatalf("error = %v, want HTTP %d", err, status)
	}
}
