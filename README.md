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
- **Stores**: `WithStore` serves another `oci.Interface`, such as `ocimem` with other settings or an `ocilayout` directory.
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

## Network conditions and faults

Every fault that matches a request applies to it, so conditions stack: delays
add up, the lowest bandwidth wins, and the first fault that drops or answers
the request ends it. Random choices (probability, jitter) come from one source
seeded by `WithSeed`, so a test replays the same schedule.

```go
srv := miniocir.RunT(t, miniocir.WithSeed(42))

// A slow, jittery link: 80-120 ms per request, 1 MB/s for bodies.
srv.Faults().Add(miniocir.Fault{Delay: 80 * time.Millisecond, Jitter: 40 * time.Millisecond, Bandwidth: 1 << 20})

// 2% of requests lose their connection.
srv.Faults().Add(miniocir.Fault{Probability: 0.02, Drop: true})

// Manifest pushes are rate limited 10% of the time.
srv.Faults().Add(miniocir.Fault{
	Match:       func(r *http.Request) bool { return r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") },
	Probability: 0.1,
	Status:      http.StatusTooManyRequests,
	Header:      http.Header{"Retry-After": {"1"}},
})
```

| Field | Effect |
| --- | --- |
| `Match`, `Probability`, `Times` | Which requests are hit, how often, and how many times at most. |
| `Delay`, `Jitter` | Latency: a fixed wait plus a random one below `Jitter`. |
| `Bandwidth` | Request and response bodies move at this many bytes per second. |
| `Drop` | The connection closes without an answer. |
| `Status`, `Header`, `Body` | The request is answered with this instead of reaching the registry. |

## GHCR provider

| Behavior | Fake |
| --- | --- |
| Authentication | `/token` turns a personal access token (basic auth password) into a registry token; no token gives `401` with a `Bearer` challenge naming `service="ghcr.io"` and the scope. |
| Token scopes | `read:packages` pulls, `write:packages` pushes (and pulls), `delete:packages` deletes through the API. |
| Roles | The user who owns a namespace, and owners of an organization, administer its packages. An organization member who creates a package administers it. Others need `Grant(repo, user, Read/Write/Admin)`. |
| Visibility | Packages start private. `SetVisibility(repo, Public)` lets clients exchange the Bearer challenge for an anonymous registry token without a PAT. Packages REST still requires its own authentication. |
| Manifest reads | A stored OCI index that is excluded by the request's `Accept` yields `404 MANIFEST_UNKNOWN`, matching an observed GHCR response. Other responses come from the OCI server. |
| Package versions | Each pushed manifest becomes a version (newest first in the API). A tag pushed again moves to the new version; the old one stays, untagged. |
| Deletion | OCI `DELETE` answers `405 UNSUPPORTED`. Versions and packages are deleted through the Packages API; the last version of a package cannot be deleted on its own (`400`). |
| Blobs | Deleting a version removes its manifest and tags. Its blobs stay fetchable. Blobs uploaded before a package's first manifest are readable only by those who may create it. |
| Referrers | The Referrers API answers `404`, so clients fall back to the referrers tag schema. |
| Restore | Deleted versions and packages restore within 30 days (`WithClock` to move time). Tags another version took meanwhile stay where they are. |
| Mounts | A cross-repository mount needs pull access to the source; otherwise the registry asks for an upload, as the distribution spec says. |
| API | `/users/{u}`, `/orgs/{o}`, `/user`, and under each of `/users/{u}`, `/orgs/{o}`, `/user`: `packages/container/{name}` (GET, DELETE, `restore`), `versions` (paging with `per_page`, `page`, `state` and a `Link` header), `versions/{id}` (GET, DELETE, `restore`). |

The public Bearer flow and OCI index mismatch were checked with read-only
requests to GHCR. REST version ordering and how deletion affects hosted blob
retention are emulator assumptions, not guarantees about GHCR.

See the [recorded GHCR public read contract](ghcr/testdata/README.md) for
its offline replay and the explicit opt-in live recheck.

## Development

```bash
go test -race ./...
golangci-lint run ./...
```
