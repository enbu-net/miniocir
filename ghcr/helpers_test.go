package ghcr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/enbu-net/miniocir"
	"github.com/enbu-net/miniocir/ghcr"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
)

const (
	alice = "alice"
	bob   = "bob"
	acme  = "acme"
	host  = "ghcr.io"
	api   = "https://api.github.com"
)

type fixture struct {
	reg   *ghcr.Registry
	srv   *miniocir.Server
	alice string // token with every scope
}

func setup(t *testing.T, opts ...ghcr.Option) *fixture {
	t.Helper()
	reg := ghcr.New(opts...)
	reg.AddUser(alice)
	reg.AddUser(bob)
	token := mustToken(t, reg, alice, ghcr.ReadPackages, ghcr.WritePackages, ghcr.DeletePackages)
	return &fixture{reg: reg, srv: miniocir.RunT(t, miniocir.WithProvider(reg), miniocir.WithTLS()), alice: token}
}

func mustToken(t *testing.T, reg *ghcr.Registry, user string, scopes ...ghcr.Scope) string {
	t.Helper()
	token, err := reg.AddToken(user, scopes...)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// repo is an oras client of ghcr.io/<name> that logs in with token, or
// anonymously when token is empty.
func (f *fixture) repo(t *testing.T, name, user, token string) *remote.Repository {
	t.Helper()
	r, err := remote.NewRepository(host + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	cred := auth.EmptyCredential
	if token != "" {
		cred = auth.Credential{Username: user, Password: token}
	}
	r.Client = &auth.Client{Client: f.srv.Client(), Credential: auth.StaticCredential(host, cred), Cache: auth.NewCache()}
	return r
}

// push uploads payload as the only layer of a manifest tagged tag.
func push(ctx context.Context, r *remote.Repository, tag string, payload []byte) (manifest, layer ocispec.Descriptor, err error) {
	layer = ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.FromBytes(payload), Size: int64(len(payload))}
	if err := r.Push(ctx, layer, bytes.NewReader(payload)); err != nil {
		return manifest, layer, err
	}
	config := ocispec.DescriptorEmptyJSON
	if err := r.Push(ctx, config, bytes.NewReader(config.Data)); err != nil {
		return manifest, layer, err
	}
	body, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    config,
		Layers:    []ocispec.Descriptor{layer},
	})
	if err != nil {
		return manifest, layer, err
	}
	manifest = ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(body), Size: int64(len(body))}
	return manifest, layer, r.PushReference(ctx, manifest, bytes.NewReader(body), tag)
}

func mustPush(t *testing.T, r *remote.Repository, tag string, payload []byte) (manifest, layer ocispec.Descriptor) {
	t.Helper()
	m, l, err := push(t.Context(), r, tag, payload)
	if err != nil {
		t.Fatalf("push %s: %v", tag, err)
	}
	return m, l
}

// call sends an API request with token and decodes a JSON answer into out.
// reply is what the API answered.
type reply struct {
	status int
	header http.Header
	what   string
}

func (f *fixture) call(t *testing.T, method, path, token string, out any) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, api+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, body)
		}
	}
	return reply{status: resp.StatusCode, header: resp.Header, what: method + " " + path}
}

type apiVersion struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Metadata struct {
		Container struct {
			Tags []string `json:"tags"`
		} `json:"container"`
	} `json:"metadata"`
}

func (f *fixture) versions(t *testing.T, scope, token string) []apiVersion {
	t.Helper()
	var out []apiVersion
	wantStatus(t, f.call(t, http.MethodGet, scope+"/versions?per_page=100", token, &out), http.StatusOK)
	return out
}

func wantStatus(t *testing.T, got reply, want int) {
	t.Helper()
	if got.status != want {
		t.Fatalf("%s: got %d, want %d", got.what, got.status, want)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
