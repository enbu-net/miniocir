package ghcr

import (
	"time"

	"github.com/docker/oci"
)

// Scope is a scope of a personal access token.
type Scope string

// The token scopes GHCR checks.
const (
	ReadPackages   Scope = "read:packages"
	WritePackages  Scope = "write:packages"
	DeletePackages Scope = "delete:packages"
)

// Role is a person's access to one package.
type Role int

// Package roles, each including the ones before it.
const (
	NoAccess Role = iota
	Read
	Write
	Admin
)

// Visibility says who may pull a package without a role.
type Visibility string

// Package visibilities.
const (
	Private Visibility = "private"
	Public  Visibility = "public"
)

// OrgRole is a person's membership of an organization.
type OrgRole int

// Organization roles. A member may create packages in the organization and
// becomes their admin; an owner is admin of every package.
const (
	Member OrgRole = iota + 1
	Owner
)

const (
	ownerUser = "User"
	ownerOrg  = "Organization"
)

type account struct {
	id      int64
	login   string
	kind    string
	members map[string]OrgRole
}

type pat struct {
	login  string
	scopes map[Scope]bool
}

// pkg is a container package: the repository owner/name.
type pkg struct {
	id         int64
	owner      *account
	name       string
	visibility Visibility
	roles      map[string]Role
	versions   []*version
	created    time.Time
	updated    time.Time
	deleted    *time.Time
}

// version is a package version: one manifest and the tags on it.
type version struct {
	id        int64
	digest    oci.Digest
	mediaType string
	content   []byte
	tags      []string
	created   time.Time
	updated   time.Time
	deleted   *time.Time
	// withPackage marks a version deleted by deleting its package, which
	// restoring the package brings back.
	withPackage bool
}

func (p *pkg) repo() string { return p.owner.login + "/" + p.name }

func (p *pkg) active() []*version {
	var out []*version
	for _, v := range p.versions {
		if v.deleted == nil {
			out = append(out, v)
		}
	}
	return out
}

func (p *pkg) version(id int64) *version {
	for _, v := range p.versions {
		if v.id == id {
			return v
		}
	}
	return nil
}

func (p *pkg) activeDigest(d oci.Digest) *version {
	for _, v := range p.versions {
		if v.deleted == nil && v.digest == d {
			return v
		}
	}
	return nil
}
