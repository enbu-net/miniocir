package ghcr_test

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/oci"
	"github.com/enbu-net/miniocir/ghcr"
	"github.com/opencontainers/go-digest"
)

const (
	publicPackage       = "homebrew/brew"
	publicContractPath  = "testdata/public-contract.json"
	ghcrURL             = "https://" + host
	maxContractResponse = 64 << 10
)

type publicRecording struct {
	Package    string             `json:"package"`
	PackageURL string             `json:"package_url"`
	Manifest   digest.Digest      `json:"manifest"`
	ObservedAt time.Time          `json:"observed_at"`
	Responses  []contractResponse `json:"responses"`
}

type contractResponse struct {
	Case            string `json:"case"`
	Status          int    `json:"status"`
	MediaType       string `json:"media_type"`
	Challenge       string `json:"challenge,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
	TokenPresent    bool   `json:"token_present,omitempty"`
	DigestMatches   bool   `json:"digest_matches,omitempty"`
	HeadMatchesGET  bool   `json:"head_matches_get,omitempty"`
	IndexDiagnostic bool   `json:"index_diagnostic,omitempty"`
	HeadEmpty       bool   `json:"head_empty,omitempty"`
}

func TestGHCRPublicContract(t *testing.T) {
	t.Parallel()
	recording := loadPublicRecording(t)
	f := setup(t)
	f.reg.AddOrg("homebrew")
	if err := f.reg.AddMember("homebrew", alice, ghcr.Owner); err != nil {
		t.Fatal(err)
	}
	r := f.repo(t, recording.Package, alice, f.alice)
	child, _ := mustPush(t, r, "contract-leaf", []byte("synthetic contract layer"))
	const tag = "contract-index"
	pushIndex(t, r, tag, child)
	if err := f.reg.SetVisibility(recording.Package, ghcr.Public); err != nil {
		t.Fatal(err)
	}
	local, err := r.Resolve(t.Context(), tag)
	if err != nil {
		t.Fatal(err)
	}
	// Compare the recorded behavior, not bytes or digest across different images.
	verifyPublicContract(t, recording.Responses, f.srv.Client(), local.Digest)
}

func TestGHCRPublicContractLive(t *testing.T) {
	t.Parallel()
	if os.Getenv("MINIOCIR_RECHECK_PUBLIC_GHCR") != "1" {
		t.Skip("set MINIOCIR_RECHECK_PUBLIC_GHCR=1 for anonymous read-only requests")
	}
	recording := loadPublicRecording(t)
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		ForceAttemptHTTP2: true, TLSHandshakeTimeout: 8 * time.Second,
	}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{
		Transport: transport, Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Logf("rechecking %s@%s at %s", publicPackage, recording.Manifest, time.Now().UTC().Format(time.RFC3339))
	verifyPublicContract(t, recording.Responses, client, recording.Manifest)
}

func loadPublicRecording(t *testing.T) publicRecording {
	t.Helper()
	b, err := os.ReadFile(publicContractPath)
	if err != nil {
		t.Fatal(err)
	}
	var recording publicRecording
	decoder := json.NewDecoder(strings.NewReader(string(b)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&recording); err != nil {
		t.Fatal(err)
	}
	if recording.Package != publicPackage || recording.PackageURL == "" || recording.ObservedAt.IsZero() ||
		recording.Manifest.Validate() != nil || recording.Manifest.Algorithm() != digest.SHA256 {
		t.Fatal("invalid public contract provenance")
	}
	return recording
}

func verifyPublicContract(t *testing.T, expected []contractResponse, client *http.Client, manifest digest.Digest) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	probe := contractProbe{client: client, ctx: ctx, manifest: manifest}
	got := probe.observe(t)
	if len(got) != len(expected) {
		t.Fatalf("got %d observations, fixture has %d", len(got), len(expected))
	}
	for i, want := range expected {
		if got[i] != want {
			t.Errorf("%s: observed %+v; recording expects %+v", want.Case, got[i], want)
		}
	}
}

type contractProbe struct {
	ctx      context.Context
	client   *http.Client
	manifest digest.Digest
	token    string
}

type contractCall struct {
	name, method, accept string
}

func (p *contractProbe) observe(t *testing.T) []contractResponse {
	t.Helper()
	manifestPath := "/v2/" + publicPackage + "/manifests/" + p.manifest.String()
	c := contractCall{"challenge", http.MethodGet, oci.MediaTypeImageIndex}
	challenge, _, _ := p.get(t, c, manifestPath)
	q := url.Values{"service": {ghcr.Service}, "scope": {"repository:" + publicPackage + ":pull"}}
	c = contractCall{"token", http.MethodGet, ""}
	token, body, _ := p.get(t, c, "/token?"+q.Encode())
	var ticket struct {
		Token string `json:"token"`
	}
	if token.Status != http.StatusOK || json.Unmarshal(body, &ticket) != nil || ticket.Token == "" {
		t.Fatalf("anonymous token request: status %d; no usable token", token.Status)
	}
	p.token, token.TokenPresent = ticket.Token, true

	calls := []contractCall{
		{"get-index", http.MethodGet, oci.MediaTypeImageIndex},
		{"head-index", http.MethodHead, oci.MediaTypeImageIndex},
		{"get-rejected-index", http.MethodGet, oci.MediaTypeDockerManifest},
		{"head-rejected-index", http.MethodHead, oci.MediaTypeDockerManifest},
	}
	got := make([]contractResponse, 0, 2+len(calls))
	got = append(got, challenge, token)
	var length int64
	for _, call := range calls {
		observation, payload, contentLength := p.get(t, call, manifestPath)
		if call.name == "get-index" {
			length = int64(len(payload))
		}
		if call.name == "head-index" {
			observation.HeadMatchesGET = length > 0 && contentLength == length
		}
		got = append(got, observation)
	}
	return got
}

func (p *contractProbe) get(t *testing.T, call contractCall, path string) (contractResponse, []byte, int64) {
	t.Helper()
	req, err := http.NewRequestWithContext(p.ctx, call.method, ghcrURL+path, nil)
	if err != nil {
		t.Fatalf("%s request: %v", call.name, err)
	}
	if call.accept != "" {
		req.Header.Set("Accept", call.accept)
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		t.Fatalf("%s request: %v", call.name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxContractResponse+1))
	if err != nil || len(body) > maxContractResponse {
		t.Fatalf("%s: could not read bounded response", call.name)
	}
	got := p.normalize(call, resp, body)
	return got, body, resp.ContentLength
}

func (p *contractProbe) normalize(call contractCall, resp *http.Response, body []byte) contractResponse {
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	got := contractResponse{
		Case: call.name, Status: resp.StatusCode, MediaType: mediaType,
		Challenge: bearerChallenge(resp.Header.Get("WWW-Authenticate")),
		HeadEmpty: call.method == http.MethodHead && len(body) == 0,
	}
	if call.accept != "" && resp.StatusCode == http.StatusOK {
		got.DigestMatches = resp.Header.Get("Docker-Content-Digest") == p.manifest.String() &&
			(call.method == http.MethodHead || digest.FromBytes(body) == p.manifest)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		var problem struct {
			Errors []struct{ Code, Message string } `json:"errors"`
		}
		if json.Unmarshal(body, &problem) == nil && len(problem.Errors) == 1 {
			got.ErrorCode = problem.Errors[0].Code
			got.IndexDiagnostic = strings.Contains(problem.Errors[0].Message, "Accept header does not support OCI indexes")
		}
	}
	return got
}

// bearerChallenge keeps the public pull parameters, not their wire order or
// comma spacing. This only covers our fixed public pull scope, not a general
// parser for arbitrary registry challenges.
func bearerChallenge(header string) string {
	if header == "" {
		return ""
	}
	scheme, rest, _ := strings.Cut(strings.TrimSpace(header), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "not Bearer"
	}
	params := make(map[string]string, 3)
	for field := range strings.SplitSeq(rest, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(field), "=")
		if ok {
			params[strings.ToLower(strings.TrimSpace(name))] = strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return "Bearer realm=" + strconv.Quote(params["realm"]) +
		",service=" + strconv.Quote(params["service"]) + ",scope=" + strconv.Quote(params["scope"])
}
