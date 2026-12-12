package ghcr

import (
	"context"
	"net/http"
	"slices"

	"github.com/docker/oci"
)

// backend records package versions as manifests arrive and refuses mounts
// from packages the pusher cannot read.
type backend struct {
	oci.Interface

	r *Registry
}

// Backend wraps store so manifest pushes create package versions. It is part
// of the miniocir.Provider interface.
func (r *Registry) Backend(store oci.Interface) oci.Interface {
	r.mu.Lock()
	r.store = store
	r.mu.Unlock()
	return backend{Interface: store, r: r}
}

// Handler serves the token endpoint and the GitHub Packages API next to the
// registry, and guards the registry. It is part of the miniocir.Provider
// interface.
func (r *Registry) Handler(registry http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodGet+" "+tokenPath, r.serveToken)
	mux.Handle(v2Path, r.guard(registry))
	r.routeAPI(mux)
	return mux
}

func (b backend) PushManifest(ctx context.Context, repo string, contents []byte, mediaType string, params *oci.PushManifestParameters) (oci.Descriptor, error) {
	// The lock spans the store write so the store and the versions see
	// pushes and deletions in the same order.
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	desc, err := b.Interface.PushManifest(ctx, repo, contents, mediaType, params)
	if err != nil {
		return desc, err
	}
	var tags []string
	if params != nil {
		tags = params.Tags
	}
	holder := principalOf(ctx)
	b.r.recordPush(holder, repo, desc, contents, tags)
	return desc, nil
}

func (b backend) MountBlob(ctx context.Context, fromRepo, toRepo string, digest oci.Digest) (oci.Descriptor, error) {
	if !b.r.mayPull(principalOf(ctx), fromRepo) {
		return oci.Descriptor{}, oci.ErrDenied
	}
	return b.Interface.MountBlob(ctx, fromRepo, toRepo, digest)
}

// recordPush adds the pushed manifest as a version of the package at repo,
// creating the package on its first push, and moves tags onto it.
func (r *Registry) recordPush(holder *pat, repo string, desc oci.Descriptor, contents []byte, tags []string) {
	now := r.now()
	p := r.livePackage(repo)
	if p == nil {
		owner, name, _ := splitRepo(repo)
		a, ok := r.accounts[owner]
		if !ok {
			a = &account{id: r.id(), login: owner, kind: ownerUser}
			r.accounts[owner] = a
		}
		p = &pkg{id: r.id(), owner: a, name: name, visibility: Private, roles: map[string]Role{}, created: now}
		if holder != nil && p.owner.kind == ownerOrg {
			p.roles[holder.login] = Admin
		}
		r.packages[repo] = p
	}
	p.updated = now
	v := p.activeDigest(desc.Digest)
	if v == nil {
		v = &version{id: r.id(), digest: desc.Digest, mediaType: desc.MediaType, content: slices.Clone(contents), created: now}
		p.versions = append(p.versions, v)
	}
	v.updated = now
	for _, tag := range tags {
		for _, other := range p.active() {
			other.tags = slices.DeleteFunc(other.tags, func(t string) bool { return t == tag })
		}
		v.tags = append(v.tags, tag)
	}
}
