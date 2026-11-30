# HAL Skills Slice 002 — production package source

Status: implemented on `feature/hal-skills-slice-002`, awaiting independent review.
Base: HAL9001 canonical main `a5dd0ed8b75d1a1a939d2b665018d578d7e2dcd3`, tree `30874f48c7b34ecea2159be726f5c54d320c79db`.
Dependency: MPR #271 / merged commit `5791de5451e6e8e38347e6ce4c558fd35967cf51`, tree `77dabdef997601c01f6d04f1c7a523875fb9a7b1`, CI `46438911800` (all jobs green), issue #253 closed completed.

## Production adapter design

`internal/skills/package_source.go` adds `MPMPackageSource`, an explicit
implementation of the existing `PackageSource` interface, bound to an
ordinary `*Client` by `Client.PackageSource()`. It reuses the client's
binary, environment and timeout, so package reads cannot silently talk
to a different store from discovery and entrypoint loading. The client
itself still does not implement `PackageSource` by accident; test
doubles remain available for fault injection.

The adapter exposes only the three delivered read actions and never
imports, exports, writes, executes or materialises anything. Skill IDs
and package paths are store identifiers, validated as canonical relative
paths; no host path is forwarded.

## Upstream contract mapping (verified against the merged P8 binary)

| HAL | MPM P8 action | Wire fields used | Contract note |
|---|---|---|---|
| `ListFiles` | `files` | `success`, `reason`, `error`, `files[].path`, `sha256`, `size_bytes`, `role` | Metadata only; no bytes. MPM caps and canonicalises the listing. |
| `ReadChunk` | `read_file` | `content`, `encoding`, `size_bytes`, `sha256`, `truncated`, `next_offset`, `terminal`, `reason` | `raw:true` requests exact bytes and the response names `base64`. MPM `offset`/`next_offset` count LINES; HAL's interface counts BYTES. The adapter pages with MPM's own continuation and slices the requested byte range from a bounded prefix. |
| `Verify` | `verify` | `verified`, `package_hash`, `checks`, `failures` | MPM's integrity result is authoritative. HAL additionally binds the expected package hash and compares listed per-file digests with `PackageDigest` via the unchanged `VerifyPackageDigest`. |

Digests are compared with an optional `sha256:` display prefix removed
on both sides; an empty digest is never accepted. A terminal
`line_too_large` result, a `success:false` refusal, an inconsistent
continuation or a source error fails closed with no bytes and no
fallback. An MPM without the P8 actions is classified
`ErrPackageUnsupported`; an unreachable one stays `ErrUnavailable`.

Safety properties preserved: exact package identity/version and
provenance, explicit UTF-8/base64 transport, bounded progressive reads
(`PackageChunkDefault` 32 KiB, `MaxPackageReadTotal` 256 KiB), correct
continuation and terminal handling, fail-closed integrity refusal,
444/666 boundary, legacy single-document behaviour, no eager package
bytes in discovery or wake, no agent-facing filesystem paths, no
automatic execution of packaged files.

## Deferred end-to-end test enabled

`internal/skills/package_e2e_p8_test.go` is the previously deferred real
package E2E. It pins a verified P8 binary with `HAL9001_MPM_BIN` (the
globally installed MPM is never assumed to include P8), imports a real
multi-file package into a disposable `MPM_WORKSPACE`, and covers:
discovery, entrypoint loading and provenance; supporting-file metadata;
exact package/file digest binding; bounded continuation; narrow-budget
refusal; binary base64 bytes; terminal oversized line; missing/invalid
member; blob corruption (both `verify` and reads refuse); incompatible
and unavailable backends.

## Verification evidence

All gates run on the exact implementation tree with
`HAL9001_MPM_BIN=/home/v/projects/mpm-p8-dev/.build/bin/mpm` (built from
merged MPM main `5791de54`):

| Gate | Result |
|---|---|
| `go build ./...`, `go vet ./...`, `go vet -tags demo ./...`, `make fmt` | rc 0 |
| `go test -count=1 ./...` | rc 0, 25 packages ok |
| `go test -race -count=1 ./internal/skills ./internal/engine ./internal/session ./internal/tui` | rc 0, 4 packages, no data race |
| real P8 end-to-end | PASS (`TestRealP8PackageEndToEnd`) |
| PTY: skill_package_checks | 19/19 |
| PTY: feature_coexistence_checks | 17/17 |
| PTY: panel_completion_checks | 147/147 |
| PTY: permission_checks | 38/38 |

HAL has no GitHub CI or branch protection equivalent to MPM's; no CI
verification is claimed. The feature branch is preserved for
independent review and is not merged to main.

## Remaining limitations / review instructions

- The E2E is explicit-env gated: without `HAL9001_MPM_BIN` it skips
  rather than testing an incompatible global MPM. Pin the binary built
  from `5791de54` to execute it.
- MPM's line-oriented read is bridged to HAL's byte-oriented interface
  by paging and slicing; for very large files this re-reads a prefix on
  each chunk. The cap (256 KiB) and fail-closed checks bound the cost.
- No operator CLI surface was added for progressive reads; the adapter
  is the production connection point for explicitly named reads.
- Reviewer should independently verify the line/byte bridge, the
  digest normalisation, and that no path can serve bytes after a
  `verify` failure. No HAL main merge, deployment or installation is
  authorised by this implementation.
