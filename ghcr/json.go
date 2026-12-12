package ghcr

import (
	"net/url"
	"strconv"
	"time"
)

const fieldID = "id"

func accountJSON(a *account) map[string]any {
	return map[string]any{"login": a.login, fieldID: a.id, "type": a.kind}
}

func scopeSeg(a *account) string {
	if a.kind == ownerOrg {
		return orgsSeg
	}
	return usersSeg
}

func packageURL(p *pkg) string {
	return apiURL + "/" + scopeSeg(p.owner) + "/" + p.owner.login + "/packages/" + packageType + "/" + url.PathEscape(p.name)
}

func packageHTMLURL(p *pkg) string {
	return htmlURL + "/" + scopeSeg(p.owner) + "/" + p.owner.login + "/packages/" + packageType + "/package/" + url.PathEscape(p.name)
}

func packageJSON(p *pkg) map[string]any {
	return map[string]any{
		fieldID:         p.id,
		"name":          p.name,
		"package_type":  packageType,
		"owner":         accountJSON(p.owner),
		"version_count": len(p.active()),
		"visibility":    string(p.visibility),
		"url":           packageURL(p),
		"html_url":      packageHTMLURL(p),
		"created_at":    p.created.UTC().Format(time.RFC3339),
		"updated_at":    p.updated.UTC().Format(time.RFC3339),
	}
}

func versionJSON(p *pkg, v *version) map[string]any {
	tags := v.tags
	if tags == nil {
		tags = []string{}
	}
	return map[string]any{
		fieldID:            v.id,
		"name":             v.digest.String(),
		"url":              packageURL(p) + "/versions/" + strconv.FormatInt(v.id, 10),
		"package_html_url": packageHTMLURL(p),
		"created_at":       v.created.UTC().Format(time.RFC3339),
		"updated_at":       v.updated.UTC().Format(time.RFC3339),
		"metadata": map[string]any{
			"package_type": packageType,
			"container":    map[string]any{"tags": tags},
		},
	}
}
