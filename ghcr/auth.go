package ghcr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

const (
	tokenPath    = "/token"
	v2Path       = "/v2/"
	actionPull   = "pull"
	actionPush   = "push"
	bearerPrefix = "Bearer "
	tokenPrefix  = "token "
	contentType  = "Content-Type"
	jsonType     = "application/json"
	headerAuth   = "Authorization"
	headerChal   = "WWW-Authenticate"
	codeUnauth   = "UNAUTHORIZED"
	codeDenied   = "DENIED"
	codeUnsupp   = "UNSUPPORTED"
)

// repoPattern finds the repository of an OCI distribution route. It matches
// the whole route, so a repository whose name holds "blobs" or "manifests"
// is not mistaken for its parent.
var repoPattern = regexp.MustCompile(`^/v2/(.+)/(blobs/uploads/[^/]*|blobs/[^/]+|manifests/[^/]+|tags/list|referrers/[^/]+)$`)

// referrersRoute starts the route of the Referrers API, which GHCR does not
// serve: clients fall back to the referrers tag schema on its 404.
const referrersRoute = "referrers/"

type decision int

const (
	allowed decision = iota
	unauthenticated
	denied
)

type principalKey struct{}

// principalOf is the token holder of a request the guard let through; nil is
// anonymous.
func principalOf(ctx context.Context) *pat {
	p, _ := ctx.Value(principalKey{}).(*pat)
	return p
}

func (p *pat) canRead() bool  { return p != nil && (p.scopes[ReadPackages] || p.scopes[WritePackages]) }
func (p *pat) canWrite() bool { return p != nil && p.scopes[WritePackages] }

// serveToken issues registry tokens: for a personal access token given as the
// password of basic auth, or anonymous ones without it.
func (r *Registry) serveToken(w http.ResponseWriter, req *http.Request) {
	holder := &pat{}
	if _, password, ok := req.BasicAuth(); ok {
		r.mu.Lock()
		p, known := r.pats[password]
		r.mu.Unlock()
		if !known {
			writeOCIError(w, http.StatusUnauthorized, codeUnauth, "bad credentials")
			return
		}
		holder = p
	}
	token := randomHex()
	r.mu.Lock()
	r.tokens[token] = holder
	r.mu.Unlock()
	w.Header().Set(contentType, jsonType)
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
}

// guard authorizes OCI requests the way GHCR does before they reach next.
func (r *Registry) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		holder := r.registryToken(req)
		m := repoPattern.FindStringSubmatch(req.URL.Path)
		if m == nil {
			if holder == nil {
				challenge(w, req, "")
				return
			}
			next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), principalKey{}, holder)))
			return
		}
		repo := m[1]
		if strings.HasPrefix(m[2], referrersRoute) {
			writeOCIError(w, http.StatusNotFound, codeUnsupp, "the referrers API is not supported")
			return
		}
		if req.Method == http.MethodDelete {
			writeOCIError(w, http.StatusMethodNotAllowed, codeUnsupp, "delete package versions through the GitHub Packages API")
			return
		}
		action := actionPull
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			action = actionPush
		}
		switch r.authorize(holder, repo, action) {
		case unauthenticated:
			challenge(w, req, repo+":"+scopeActions(action))
		case denied:
			writeOCIError(w, http.StatusForbidden, codeDenied, "permission denied for "+repo)
		default:
			req = req.WithContext(context.WithValue(req.Context(), principalKey{}, holder))
			if action == actionPull && strings.HasPrefix(m[2], "manifests/") {
				serveManifest(next, w, req)
				return
			}
			next.ServeHTTP(w, req)
		}
	})
}

func (r *Registry) registryToken(req *http.Request) *pat {
	token, ok := strings.CutPrefix(req.Header.Get(headerAuth), bearerPrefix)
	if !ok {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tokens[token]
}

// authorize decides whether holder may take action on repo.
func (r *Registry) authorize(holder *pat, repo, action string) decision {
	r.mu.Lock()
	defer r.mu.Unlock()
	// A deleted package keeps its roles: its blobs are still stored.
	p := r.packages[repo]
	live := p != nil && p.deleted == nil
	if holder == nil {
		return unauthenticated
	}
	// Public pulls still need a registry bearer, which /token can issue
	// without a personal access token.
	if action == actionPull && live && p.visibility == Public {
		return allowed
	}
	if holder.login == "" {
		return unauthenticated
	}
	if action == actionPull {
		// Before its first manifest a package does not exist, but blobs
		// uploaded for it do: only those who may create it read them.
		if !holder.canRead() || (p == nil && !r.mayCreate(holder.login, repo)) || (p != nil && r.role(holder.login, p) < Read) {
			return denied
		}
		return allowed
	}
	if !holder.canWrite() {
		return denied
	}
	if !live {
		if r.mayCreate(holder.login, repo) {
			return allowed
		}
		return denied
	}
	if r.role(holder.login, p) < Write {
		return denied
	}
	return allowed
}

// mayPull reports whether holder may read repo, for cross-repository mounts.
func (r *Registry) mayPull(holder *pat, repo string) bool {
	return r.authorize(holder, repo, actionPull) == allowed
}

func scopeActions(action string) string {
	if action == actionPush {
		return actionPull + "," + actionPush
	}
	return actionPull
}

func challenge(w http.ResponseWriter, req *http.Request, scope string) {
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}
	value := fmt.Sprintf(`Bearer realm=%q,service=%q`, scheme+"://"+req.Host+tokenPath, Service)
	if scope != "" {
		value += fmt.Sprintf(`,scope=%q`, "repository:"+scope)
	}
	w.Header().Set(headerChal, value)
	writeOCIError(w, http.StatusUnauthorized, codeUnauth, "authentication required")
}

func writeOCIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set(contentType, jsonType)
	w.WriteHeader(status)
	body := map[string]any{"errors": []map[string]string{{"code": code, "message": message}}}
	_ = json.NewEncoder(w).Encode(body)
}
