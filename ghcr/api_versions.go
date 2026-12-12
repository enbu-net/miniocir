package ghcr

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/docker/oci"
)

const (
	defaultPerPage = 30
	maxPerPage     = 100
	headerLink     = "Link"
)

func (r *Registry) getPackage(c *call) {
	if c.pkg.deleted != nil {
		writeAPIError(c.w, http.StatusNotFound, msgNotFound)
		return
	}
	writeJSON(c.w, http.StatusOK, packageJSON(c.pkg))
}

func (r *Registry) listVersions(c *call) {
	if c.pkg.deleted != nil {
		writeAPIError(c.w, http.StatusNotFound, msgNotFound)
		return
	}
	q := c.req.URL.Query()
	wantDeleted := q.Get("state") == stateDeleted
	var list []*version
	for _, v := range slices.Backward(c.pkg.versions) {
		if (v.deleted != nil) == wantDeleted {
			list = append(list, v)
		}
	}
	perPage := queryInt(q.Get("per_page"), defaultPerPage, maxPerPage)
	page := queryInt(q.Get("page"), 1, 0)
	last := max(1, (len(list)+perPage-1)/perPage)
	if page < last {
		link := *c.req.URL
		set := func(n int) string {
			v := link.Query()
			v.Set("page", strconv.Itoa(n))
			link.RawQuery = v.Encode()
			return apiURL + link.RequestURI()
		}
		c.w.Header().Set(headerLink, fmt.Sprintf(`<%s>; rel="next", <%s>; rel="last"`, set(page+1), set(last)))
	}
	start := len(list)
	if page <= last {
		start = min(len(list), (page-1)*perPage)
	}
	end := min(len(list), start+perPage)
	out := make([]map[string]any, 0, end-start)
	for _, v := range list[start:end] {
		out = append(out, versionJSON(c.pkg, v))
	}
	writeJSON(c.w, http.StatusOK, out)
}

func (r *Registry) getVersion(c *call) {
	v := c.version()
	if v == nil || v.deleted != nil || c.pkg.deleted != nil {
		writeAPIError(c.w, http.StatusNotFound, msgNotFound)
		return
	}
	writeJSON(c.w, http.StatusOK, versionJSON(c.pkg, v))
}

func (r *Registry) deleteVersion(c *call) {
	v := c.version()
	if v == nil || v.deleted != nil || c.pkg.deleted != nil {
		writeAPIError(c.w, http.StatusNotFound, msgNotFound)
		return
	}
	if !r.mayAdmin(c, DeletePackages) {
		return
	}
	if len(c.pkg.active()) == 1 {
		writeAPIError(c.w, http.StatusBadRequest, msgLastVer)
		return
	}
	r.unpublish(c.req.Context(), c.repo, v, false)
	c.w.WriteHeader(http.StatusNoContent)
}

func (r *Registry) restoreVersion(c *call) {
	v := c.version()
	if v == nil || v.deleted == nil || c.pkg.deleted != nil || !r.restorable(*v.deleted) {
		writeAPIError(c.w, http.StatusNotFound, msgNotDeleted)
		return
	}
	if !r.mayAdmin(c, WritePackages) {
		return
	}
	if c.pkg.activeDigest(v.digest) != nil {
		writeAPIError(c.w, http.StatusConflict, msgDigestLive)
		return
	}
	if err := r.republish(c.req.Context(), c.pkg, v); err != nil {
		writeAPIError(c.w, http.StatusInternalServerError, err.Error())
		return
	}
	c.w.WriteHeader(http.StatusNoContent)
}

func (r *Registry) deletePackage(c *call) {
	if c.pkg.deleted != nil {
		writeAPIError(c.w, http.StatusNotFound, msgNotFound)
		return
	}
	if !r.mayAdmin(c, DeletePackages) {
		return
	}
	for _, v := range c.pkg.active() {
		r.unpublish(c.req.Context(), c.repo, v, true)
	}
	now := r.now()
	c.pkg.deleted = &now
	c.w.WriteHeader(http.StatusNoContent)
}

func (r *Registry) restorePackage(c *call) {
	if c.pkg.deleted == nil || !r.restorable(*c.pkg.deleted) {
		writeAPIError(c.w, http.StatusNotFound, msgNotDeleted)
		return
	}
	if !r.mayAdmin(c, WritePackages) {
		return
	}
	if err := r.republishAll(c.req.Context(), c.pkg); err != nil {
		writeAPIError(c.w, http.StatusInternalServerError, err.Error())
		return
	}
	c.pkg.deleted = nil
	c.w.WriteHeader(http.StatusNoContent)
}

// republishAll puts back every version deleted with p. An index needs the
// manifests it lists, which may be newer versions, so it retries what failed
// while anything else succeeds. If some version still fails, it deletes the
// ones it put back again, leaving the package as it was.
func (r *Registry) republishAll(ctx context.Context, p *pkg) error {
	var pending, done []*version
	for _, v := range p.versions {
		if v.withPackage {
			pending = append(pending, v)
		}
	}
	for len(pending) > 0 {
		var failed []*version
		var last error
		for _, v := range pending {
			if err := r.republish(ctx, p, v); err != nil {
				failed, last = append(failed, v), err
				continue
			}
			done = append(done, v)
		}
		if len(failed) == len(pending) {
			for _, v := range slices.Backward(done) {
				r.unpublish(ctx, p.repo(), v, true)
			}
			return last
		}
		pending = failed
	}
	return nil
}

// unpublish removes v's tags and manifest from the registry. Its blobs stay.
func (r *Registry) unpublish(ctx context.Context, repo string, v *version, withPackage bool) {
	for _, tag := range v.tags {
		_ = r.store.DeleteTag(ctx, repo, tag)
	}
	_ = r.store.DeleteManifest(ctx, repo, v.digest)
	now := r.now()
	v.deleted, v.withPackage = &now, withPackage
}

// republish puts a deleted version back with those of its tags no other
// version took meanwhile.
func (r *Registry) republish(ctx context.Context, p *pkg, v *version) error {
	var tags []string
	for _, tag := range v.tags {
		if !slices.ContainsFunc(p.active(), func(o *version) bool { return slices.Contains(o.tags, tag) }) {
			tags = append(tags, tag)
		}
	}
	params := &oci.PushManifestParameters{Digest: v.digest, Tags: tags}
	if _, err := r.store.PushManifest(ctx, p.repo(), v.content, v.mediaType, params); err != nil {
		return err
	}
	v.tags, v.deleted, v.withPackage, v.updated = tags, nil, false, r.now()
	return nil
}

func (r *Registry) restorable(deleted time.Time) bool {
	return r.now().Sub(deleted) <= RestoreWindow
}

func (c *call) version() *version {
	id, err := strconv.ParseInt(c.req.PathValue("id"), 10, 64)
	if err != nil {
		return nil
	}
	return c.pkg.version(id)
}

// queryInt parses a positive query value, falling back to def and capped at
// limit when limit is positive.
func queryInt(s string, def, limit int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		n = def
	}
	if limit > 0 {
		n = min(n, limit)
	}
	return n
}
