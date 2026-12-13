package ghcr_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/enbu-net/miniocir/ghcr"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
)

func TestHugePageIsEmpty(t *testing.T) {
	t.Parallel()
	f := setup(t)
	mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("one"))
	var page []apiVersion
	wantStatus(t, f.call(t, http.MethodGet, appScope+"/versions?page=9223372036854775807", f.alice, &page), http.StatusOK)
	if len(page) != 0 {
		t.Fatalf("page = %+v", page)
	}
}

func TestNestedNameIsItsOwnPackage(t *testing.T) {
	t.Parallel()
	f := setup(t)
	mustPush(t, f.repo(t, "alice/base", alice, f.alice), "v1", []byte("base"))
	mustPush(t, f.repo(t, "alice/base/blobs/secret", alice, f.alice), "v1", []byte("secret"))
	if err := f.reg.SetVisibility("alice/base", ghcr.Public); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo(t, "alice/base", "", "").Resolve(t.Context(), "v1"); err != nil {
		t.Fatalf("public parent: %v", err)
	}
	_, err := f.repo(t, "alice/base/blobs/secret", "", "").Resolve(t.Context(), "v1")
	wantCode(t, err, http.StatusUnauthorized)
}

func TestDeletedPackageKeepsItsRoles(t *testing.T) {
	t.Parallel()
	f := setup(t)
	_, layer := mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("private"))
	wantStatus(t, f.call(t, http.MethodDelete, appScope, f.alice, nil), http.StatusNoContent)

	token := mustToken(t, f.reg, bob, ghcr.WritePackages)
	_, err := content.FetchAll(t.Context(), f.repo(t, "alice/app", bob, token).Blobs(), layer)
	wantCode(t, err, http.StatusForbidden)
	uploaded := false
	err = f.repo(t, "bob/x", bob, token).Mount(t.Context(), layer, "alice/app", func() (io.ReadCloser, error) {
		uploaded = true
		return io.NopCloser(strings.NewReader("private")), nil
	})
	if err != nil || !uploaded {
		t.Fatalf("mount from a deleted package: err %v, uploaded %v", err, uploaded)
	}
}

func TestRestorePackageWithIndexBeforeItsManifest(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	child, _ := mustPush(t, r, "child", []byte("c"))
	pushIndex(t, r, "index", child)
	// Delete the child's version and push it again: it is now newer than the
	// index that lists it.
	id := f.versions(t, appScope, f.alice)[1].ID
	wantStatus(t, f.call(t, http.MethodDelete, appScope+"/versions/"+itoa(id), f.alice, nil), http.StatusNoContent)
	mustPush(t, r, "child", []byte("c"))

	wantStatus(t, f.call(t, http.MethodDelete, appScope, f.alice, nil), http.StatusNoContent)
	wantStatus(t, f.call(t, http.MethodPost, appScope+"/restore", f.alice, nil), http.StatusNoContent)
	for _, tag := range []string{"child", "index"} {
		if _, err := r.Resolve(t.Context(), tag); err != nil {
			t.Fatalf("%s after restore: %v", tag, err)
		}
	}
}

func pushIndex(t *testing.T, r *remote.Repository, tag string, manifests ...ocispec.Descriptor) {
	t.Helper()
	body, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: digest.FromBytes(body), Size: int64(len(body))}
	if err := r.PushReference(t.Context(), desc, bytes.NewReader(body), tag); err != nil {
		t.Fatal(err)
	}
}

func TestRestorePackageWhoseIndexListsADeletedManifest(t *testing.T) {
	t.Parallel()
	f := setup(t)
	r := f.repo(t, "alice/app", alice, f.alice)
	child, _ := mustPush(t, r, "child", []byte("c"))
	pushIndex(t, r, "index", child)
	vs := f.versions(t, appScope, f.alice)
	indexPath := appScope + "/versions/" + itoa(vs[0].ID)
	childPath := appScope + "/versions/" + itoa(vs[1].ID)
	wantStatus(t, f.call(t, http.MethodDelete, childPath, f.alice, nil), http.StatusNoContent)
	wantStatus(t, f.call(t, http.MethodDelete, appScope, f.alice, nil), http.StatusNoContent)

	// The package comes back; the index waits for the manifest it lists.
	wantStatus(t, f.call(t, http.MethodPost, appScope+"/restore", f.alice, nil), http.StatusNoContent)
	if _, err := r.Resolve(t.Context(), "index"); err == nil {
		t.Fatal("index restored without the manifest it lists")
	}
	wantStatus(t, f.call(t, http.MethodPost, childPath+"/restore", f.alice, nil), http.StatusNoContent)
	wantStatus(t, f.call(t, http.MethodPost, indexPath+"/restore", f.alice, nil), http.StatusNoContent)
	if _, err := r.Resolve(t.Context(), "index"); err != nil {
		t.Fatalf("index after restoring both: %v", err)
	}
}

func TestReferrersAPIIsNotServed(t *testing.T) {
	t.Parallel()
	f := setup(t)
	m, _ := mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("one"))
	if err := f.reg.SetVisibility("alice/app", ghcr.Public); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+"/v2/alice/app/referrers/"+m.Digest.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("referrers: %s", resp.Status)
	}
}

func TestAddUserKeepsAnExistingAccount(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.reg.AddUser(alice)
	f.reg.AddOrg(alice)
	mustPush(t, f.repo(t, "alice/app", alice, f.alice), "v1", []byte("one"))
	var acct struct{ Type string }
	wantStatus(t, f.call(t, http.MethodGet, "/users/alice", "", &acct), http.StatusOK)
	if acct.Type != "User" {
		t.Fatalf("type = %q", acct.Type)
	}
}

func TestBlobsBeforeTheFirstManifestStayPrivate(t *testing.T) {
	t.Parallel()
	f := setup(t)
	payload := []byte("draft")
	desc := ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.FromBytes(payload), Size: int64(len(payload))}
	if err := f.repo(t, "alice/draft", alice, f.alice).Push(t.Context(), desc, bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	r := f.repo(t, "alice/draft", bob, mustToken(t, f.reg, bob, ghcr.ReadPackages))
	_, err := content.FetchAll(t.Context(), r.Blobs(), desc)
	wantCode(t, err, http.StatusForbidden)
}
