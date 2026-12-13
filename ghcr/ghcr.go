// Package ghcr is a miniocir Provider that behaves like GitHub's container
// registry (ghcr.io) together with the container part of the GitHub Packages
// REST API (api.github.com): registry tokens from personal access tokens,
// package roles and visibility, package versions that follow manifest pushes,
// version deletion and restore through the API only, and blobs that outlive
// the manifests that referenced them.
package ghcr

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/docker/oci"
)

// Service is the service name GHCR's token challenge names.
const Service = "ghcr.io"

// RestoreWindow is how long a deleted package or version can be restored.
const RestoreWindow = 30 * 24 * time.Hour

const patPrefix = "ghp_"

var (
	errNoAccount = errors.New("ghcr: no such user or organization")
	errNoPackage = errors.New("ghcr: no such package")
	errNotOrg    = errors.New("ghcr: not an organization")
)

// Registry is the state of the fake: accounts, tokens and packages. Pass it to
// miniocir.WithProvider of one Server; it serves the store of that Server.
type Registry struct {
	mu       sync.Mutex
	now      func() time.Time
	nextID   int64
	accounts map[string]*account
	pats     map[string]*pat
	tokens   map[string]*pat
	packages map[string]*pkg
	store    oci.Interface
}

// Option configures a Registry.
type Option func(*Registry)

// WithClock makes the registry read the time from now, for timestamps and the
// restore window.
func WithClock(now func() time.Time) Option { return func(r *Registry) { r.now = now } }

// New returns an empty registry.
func New(opts ...Option) *Registry {
	r := &Registry{
		now:      time.Now,
		accounts: map[string]*account{},
		pats:     map[string]*pat{},
		tokens:   map[string]*pat{},
		packages: map[string]*pkg{},
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

func (r *Registry) id() int64 {
	r.nextID++
	return r.nextID
}

// AddUser creates a user account. A login that exists already is left as
// it is.
func (r *Registry) AddUser(login string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.accounts[login]; !ok {
		r.accounts[login] = &account{id: r.id(), login: login, kind: ownerUser}
	}
}

// AddOrg creates an organization. A login that exists already is left as it
// is.
func (r *Registry) AddOrg(login string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.accounts[login]; !ok {
		r.accounts[login] = &account{id: r.id(), login: login, kind: ownerOrg, members: map[string]OrgRole{}}
	}
}

// AddMember makes user a member or owner of org.
func (r *Registry) AddMember(org, user string, role OrgRole) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.accounts[org]
	if !ok {
		return errNoAccount
	}
	if a.kind != ownerOrg {
		return errNotOrg
	}
	a.members[user] = role
	return nil
}

// AddToken issues a personal access token of user with scopes and returns it.
// It is the password of a docker login and the bearer token of the API.
func (r *Registry) AddToken(user string, scopes ...Scope) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.accounts[user]; !ok || a.kind != ownerUser {
		return "", errNoAccount
	}
	p := &pat{login: user, scopes: map[Scope]bool{}}
	for _, s := range scopes {
		p.scopes[s] = true
	}
	token := patPrefix + randomHex()
	r.pats[token] = p
	return token, nil
}

// SetVisibility sets who may pull the package at repo (owner/name).
func (r *Registry) SetVisibility(repo string, v Visibility) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.packages[repo]
	if !ok {
		return errNoPackage
	}
	p.visibility = v
	return nil
}

// Grant gives user role on the package at repo (owner/name).
func (r *Registry) Grant(repo, user string, role Role) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.packages[repo]
	if !ok {
		return errNoPackage
	}
	p.roles[user] = role
	return nil
}

// role is login's role on p.
func (r *Registry) role(login string, p *pkg) Role {
	if p.owner.kind == ownerUser && p.owner.login == login {
		return Admin
	}
	if p.owner.members[login] == Owner {
		return Admin
	}
	return p.roles[login]
}

// mayCreate reports whether login may create a package at repo.
func (r *Registry) mayCreate(login, repo string) bool {
	owner, _, ok := splitRepo(repo)
	if !ok {
		return false
	}
	a, ok := r.accounts[owner]
	if !ok {
		return false
	}
	if a.kind == ownerUser {
		return a.login == login
	}
	return a.members[login] != 0
}

// livePackage is the package at repo unless it is missing or deleted.
func (r *Registry) livePackage(repo string) *pkg {
	p, ok := r.packages[repo]
	if !ok || p.deleted != nil {
		return nil
	}
	return p
}

// splitRepo splits owner/name, where name may hold further slashes.
func splitRepo(repo string) (owner, name string, ok bool) {
	owner, name, ok = strings.Cut(repo, "/")
	return owner, name, ok && owner != "" && name != ""
}

func randomHex() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
