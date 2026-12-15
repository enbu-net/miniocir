# Recorded GHCR public read contract

[public-contract.json](public-contract.json) records a small set of
observations for GitHub's public Homebrew package. The source reference is a
manifest digest, not a mutable tag. The fixture stores only the timestamp,
public source, status, selected normalized headers, and body properties.
It does not store the anonymous Bearer token or image bytes.

The ordinary test seeds a synthetic OCI index into a loopback TLS miniocir
server. It runs the same request sequence as the optional live check.
Success compares each response to the digest and length of **its own**
representation. The hosted and synthetic artifacts are not byte-identical.
Challenge parameter order and comma spacing are normalized, and the token
is checked only for presence. Transient request IDs, cache and rate-limit
headers, token bytes, and unrelated error details are not compared.

From this repository:

```sh
go test ./ghcr -run '^TestGHCRPublicContract$' -count=20
MINIOCIR_RECHECK_PUBLIC_GHCR=1 go test ./ghcr -run '^TestGHCRPublicContractLive$' -count=1 -v
```

The first command never contacts GHCR; it is also part of ordinary test runs.
The second makes at most six anonymous GET/HEAD requests, uses no GitHub
credentials, disallows redirects and caps response sizes and total time.
Its one anonymous token is held in memory. A mismatch, unreachable host or
missing pinned version fails visibly and never edits the fixture. Review
differences before updating the dated recording. Do not substitute a new tag
or rewrite expected results automatically.

These cases do not establish registry availability, authenticated GitHub
Packages REST ordering, or blob retention/garbage collection after deletion.
