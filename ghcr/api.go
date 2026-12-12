package ghcr

import (
	"encoding/json"
	"net/http"
	"strings"
)

// The GitHub REST API paths and fields the fake serves.
const (
	apiURL        = "https://api.github.com"
	htmlURL       = "https://github.com"
	usersSeg      = "users"
	orgsSeg       = "orgs"
	userPath      = "/user"
	containerPath = "/packages/container/{name}"
	versionsPath  = containerPath + "/versions"
	versionPath   = versionsPath + "/{id}"
	restoreSuffix = "/restore"
	packageType   = "container"
	stateDeleted  = "deleted"

	msgNotFound   = "Not Found"
	msgNeedAuth   = "Requires authentication"
	msgBadCreds   = "Bad credentials"
	msgForbidden  = "You do not have permission to perform this action"
	msgLastVer    = "You cannot delete the last version of a package. You must delete the package instead."
	msgNotDeleted = "This package or version is not deleted, or can no longer be restored"
	msgDigestLive = "Another version with this digest exists"
)

// routeAPI adds the container part of the GitHub Packages REST API for each of
// /users/{owner}, /orgs/{owner} and /user (the token holder).
func (r *Registry) routeAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /"+usersSeg+"/{owner}", r.serveAccount(ownerUser))
	mux.HandleFunc("GET /"+orgsSeg+"/{owner}", r.serveAccount(ownerOrg))
	mux.HandleFunc("GET "+userPath, r.serveSelf)
	for _, prefix := range []string{"/" + usersSeg + "/{owner}", "/" + orgsSeg + "/{owner}", userPath} {
		h := func(f func(*call)) http.HandlerFunc { return r.api(prefix, f) }
		mux.HandleFunc("GET "+prefix+containerPath, h(r.getPackage))
		mux.HandleFunc("DELETE "+prefix+containerPath, h(r.deletePackage))
		mux.HandleFunc("POST "+prefix+containerPath+restoreSuffix, h(r.restorePackage))
		mux.HandleFunc("GET "+prefix+versionsPath, h(r.listVersions))
		mux.HandleFunc("GET "+prefix+versionPath, h(r.getVersion))
		mux.HandleFunc("DELETE "+prefix+versionPath, h(r.deleteVersion))
		mux.HandleFunc("POST "+prefix+versionPath+restoreSuffix, h(r.restoreVersion))
	}
}

// call is one authenticated API request about one package, handled with the
// registry locked.
type call struct {
	w      http.ResponseWriter
	req    *http.Request
	holder *pat
	repo   string
	pkg    *pkg // the package at repo, deleted or not; nil if none
}

func (r *Registry) api(prefix string, f func(*call)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		holder, status := r.apiToken(req)
		if status != 0 {
			msg := msgNeedAuth
			if status == http.StatusUnauthorized && req.Header.Get(headerAuth) != "" {
				msg = msgBadCreds
			}
			writeAPIError(w, status, msg)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		owner := req.PathValue("owner")
		kind := ownerOrg
		switch {
		case prefix == userPath:
			owner, kind = holder.login, ownerUser
		case strings.HasPrefix(prefix, "/"+usersSeg):
			kind = ownerUser
		}
		if a, ok := r.accounts[owner]; !ok || a.kind != kind {
			writeAPIError(w, http.StatusNotFound, msgNotFound)
			return
		}
		repo := owner + "/" + req.PathValue("name")
		c := &call{w: w, req: req, holder: holder, repo: repo, pkg: r.packages[repo]}
		if c.pkg == nil || !holder.canRead() || (c.pkg.visibility != Public && r.role(holder.login, c.pkg) < Read) {
			writeAPIError(w, http.StatusNotFound, msgNotFound)
			return
		}
		f(c)
	}
}

// apiToken finds the personal access token of an API request, given as
// "Bearer" or "token".
func (r *Registry) apiToken(req *http.Request) (*pat, int) {
	h := req.Header.Get(headerAuth)
	token, ok := strings.CutPrefix(h, bearerPrefix)
	if !ok {
		token, ok = strings.CutPrefix(h, tokenPrefix)
	}
	if !ok {
		return nil, http.StatusUnauthorized
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p, known := r.pats[token]
	if !known {
		return nil, http.StatusUnauthorized
	}
	return p, 0
}

func (r *Registry) serveAccount(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		a, ok := r.accounts[req.PathValue("owner")]
		r.mu.Unlock()
		// /users/{login} answers for organizations too, as GitHub does.
		if !ok || (kind == ownerOrg && a.kind != ownerOrg) {
			writeAPIError(w, http.StatusNotFound, msgNotFound)
			return
		}
		writeJSON(w, http.StatusOK, accountJSON(a))
	}
}

func (r *Registry) serveSelf(w http.ResponseWriter, req *http.Request) {
	holder, status := r.apiToken(req)
	if status != 0 {
		writeAPIError(w, status, msgNeedAuth)
		return
	}
	r.mu.Lock()
	a := r.accounts[holder.login]
	r.mu.Unlock()
	writeJSON(w, http.StatusOK, accountJSON(a))
}

// mayAdmin reports whether the call's holder administers the package and
// holds scope; it answers 403 when not.
func (r *Registry) mayAdmin(c *call, scope Scope) bool {
	if c.holder.scopes[scope] && r.role(c.holder.login, c.pkg) >= Admin {
		return true
	}
	writeAPIError(c.w, http.StatusForbidden, msgForbidden)
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set(contentType, jsonType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"message": message})
}
