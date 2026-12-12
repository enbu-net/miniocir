# miniocir

In-memory OCI registry emulator for Go tests, in the spirit of
[miniredis](https://github.com/alicebob/miniredis). It runs a real HTTP
registry on a loopback port, so any client (oras-go, go-containerregistry,
docker/oci) talks to it as it would to a real one.

The registry itself is [docker/oci](https://github.com/docker/oci)'s
`ociserver` over `ocimem`, which passes the OCI distribution conformance tests.
miniocir adds two extension points on top:

- **Providers** make the registry behave like a particular service. A provider
  wraps the content store (to record state as content arrives) and the HTTP
  handler (to authenticate, authorize and serve the service's own APIs).
  `miniocir.Plain` is an open registry; `ghcr` is GitHub's container registry.
- **Faults** inject delays and error responses into any request, for rate
  limits, outages and slow networks.

```go
reg := ghcr.New()
reg.AddUser("alice")
token, _ := reg.AddToken("alice", ghcr.ReadPackages, ghcr.WritePackages, ghcr.DeletePackages)

srv := miniocir.RunT(t, miniocir.WithProvider(reg), miniocir.WithTLS())

// srv.Client() sends every host to the fake, so a client configured for
// ghcr.io and api.github.com needs no other change.
repo, _ := remote.NewRepository("ghcr.io/alice/app")
repo.Client = &auth.Client{
	Client:     srv.Client(),
	Credential: auth.StaticCredential("ghcr.io", auth.Credential{Username: "alice", Password: token}),
}

srv.Faults().Add(miniocir.Fault{Status: http.StatusTooManyRequests, Times: 1})
```

## GHCR provider

| Behavior | Fake |
| --- | --- |
| Authentication | `/token` turns a personal access token (basic auth password) into a registry token; no token gives `401` with a `Bearer` challenge naming `service="ghcr.io"` and the scope. |
| Token scopes | `read:packages` pulls, `write:packages` pushes (and pulls), `delete:packages` deletes through the API. |
| Roles | The user who owns a namespace, and owners of an organization, administer its packages. An organization member who creates a package administers it. Others need `Grant(repo, user, Read/Write/Admin)`. |
| Visibility | Packages start private. `SetVisibility(repo, Public)` lets anyone pull without a token. |
| Package versions | Each pushed manifest becomes a version (newest first in the API). A tag pushed again moves to the new version; the old one stays, untagged. |
| Deletion | OCI `DELETE` answers `405 UNSUPPORTED`. Versions and packages are deleted through the Packages API; the last version of a package cannot be deleted on its own (`400`). |
| Blobs | Deleting a version removes its manifest and tags. Its blobs stay fetchable. |
| Restore | Deleted versions and packages restore within 30 days (`WithClock` to move time). Tags another version took meanwhile stay where they are. |
| Mounts | A cross-repository mount needs pull access to the source; otherwise the registry asks for an upload, as the distribution spec says. |
| API | `/users/{u}`, `/orgs/{o}`, `/user`, and under each of `/users/{u}`, `/orgs/{o}`, `/user`: `packages/container/{name}` (GET, DELETE, `restore`), `versions` (paging with `per_page`, `page`, `state` and a `Link` header), `versions/{id}` (GET, DELETE, `restore`). |

Some of these are what GitHub documents; the rest are assumptions to check
against a real ghcr.io and correct here.

## Development

```bash
go test -race ./...
golangci-lint run ./...
```
