// Package miniocir runs an in-memory OCI registry for tests. A Provider makes
// it behave like a particular registry service (see the ghcr package), and
// Faults inject failures into any request.
package miniocir

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/docker/oci"
	"github.com/docker/oci/ocimem"
	"github.com/docker/oci/ociserver"
)

// Provider makes the registry behave like one registry service. A Provider
// sees the store before the OCI routes do and the routes before a client does,
// so it can record state, enforce access and serve its own APIs.
type Provider interface {
	// Backend wraps the in-memory store that the OCI routes serve.
	Backend(store oci.Interface) oci.Interface
	// Handler wraps the OCI routes. It may answer a request itself, such as a
	// token endpoint or a management API, or pass it to registry.
	Handler(registry http.Handler) http.Handler
}

// Plain is the Provider of an open registry: anyone may read and write.
type Plain struct{}

// Backend returns store unchanged.
func (Plain) Backend(store oci.Interface) oci.Interface { return store }

// Handler returns registry unchanged.
func (Plain) Handler(registry http.Handler) http.Handler { return registry }

type config struct {
	provider Provider
	store    oci.Interface
	tls      bool
	seed     uint64
}

// Option configures a Server.
type Option func(*config)

// WithProvider makes the server behave like p. The default is Plain.
func WithProvider(p Provider) Option { return func(c *config) { c.provider = p } }

// WithStore serves store instead of a fresh in-memory one, such as an
// ocimem registry with other settings or an ocilayout directory.
func WithStore(store oci.Interface) Option { return func(c *config) { c.store = store } }

// WithTLS serves HTTPS with a certificate that Client and Transport trust.
func WithTLS() Option { return func(c *config) { c.tls = true } }

// WithSeed seeds the random choices of Faults (probability and jitter), so a
// test replays the same schedule. The default seed is zero.
func WithSeed(seed uint64) Option { return func(c *config) { c.seed = seed } }

// Server is a running registry.
type Server struct {
	srv    *httptest.Server
	store  oci.Interface
	faults *Faults
}

// Run starts a registry on a loopback port. Close it when done.
func Run(opts ...Option) (*Server, error) {
	cfg := config{provider: Plain{}, store: ocimem.New()}
	for _, o := range opts {
		o(&cfg)
	}
	registry, err := ociserver.New(cfg.provider.Backend(cfg.store), nil)
	if err != nil {
		return nil, err
	}
	s := &Server{store: cfg.store, faults: newFaults(cfg.seed)}
	s.srv = httptest.NewUnstartedServer(s.faults.wrap(cfg.provider.Handler(registry)))
	if cfg.tls {
		s.srv.StartTLS()
	} else {
		s.srv.Start()
	}
	return s, nil
}

// RunT starts a registry that closes when t ends.
func RunT(tb testing.TB, opts ...Option) *Server {
	tb.Helper()
	s, err := Run(opts...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(s.Close)
	return s
}

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// URL is the server's base URL, such as http://127.0.0.1:41234.
func (s *Server) URL() string { return s.srv.URL }

// Host is the server's host and port, the registry part of a reference.
func (s *Server) Host() string {
	u, err := url.Parse(s.srv.URL)
	if err != nil {
		return ""
	}
	return u.Host
}

// Store is the registry's content, bypassing the provider. Use it to seed or
// inspect content in a test.
func (s *Server) Store() oci.Interface { return s.store }

// Faults are the failures this server injects.
func (s *Server) Faults() *Faults { return s.faults }

// Transport sends every request to this server whatever its host, so a client
// configured for a real service (ghcr.io, api.github.com) talks to the fake.
// The request keeps its Host header, which a Provider may use.
func (s *Server) Transport() http.RoundTripper {
	base := s.srv.Client().Transport
	target, _ := url.Parse(s.srv.URL)
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		out := r.Clone(r.Context())
		out.URL.Scheme = target.Scheme
		out.URL.Host = target.Host
		if out.Host == "" {
			out.Host = r.URL.Host
		}
		resp, err := base.RoundTrip(out)
		if resp != nil {
			// Clients read the host of a challenge from the response's
			// request, which must stay the one they sent.
			resp.Request = r
		}
		return resp, err
	})
}

// Client is an http.Client that uses Transport.
func (s *Server) Client() *http.Client { return &http.Client{Transport: s.Transport()} }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
