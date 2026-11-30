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
| `ReadChunk` | `read_file` | `content`, `encoding`, `size_bytes`, `sha256`, `truncated`, `offset`, `next_offset`, `lines`, `path`, `source`, `terminal`, `reason` | `raw:true` requests exact bytes and the response names `base64`. MPM `offset`/`next_offset` count LINES; HAL's interface counts BYTES. The adapter uses a FIXED 32 KiB upstream page budget (never the residual HAL range), follows MPM's own continuation, and slices the requested byte range only after assembling a bounded prefix. |
| `Verify` | `verify` (+ `files` when expected file digests are supplied) | `verified`, `package_hash`, `checks`, `failures`; file `path`/`sha256`/`size_bytes` | MPM's integrity result is authoritative. HAL binds the expected package hash and compares listed per-file digests with `PackageDigest`. `verified:true` with any failure entry is refused; listing identity, duplicate paths and malformed digests are refused. |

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


## Bounds and integrity layers (remediation)

The upstream page budget is a constant 32 KiB (`packageUpstreamPageBudget`)
and does not shrink as bytes are assembled. Overfetch is bounded by at
most one page: the temporary prefix may reach at most
`MaxPackageReadTotal + PackageChunkDefault` (288 KiB) while a returned
chunk never exceeds `PackageChunkDefault` (32 KiB) and the assembled file
never exceeds `MaxPackageReadTotal` (256 KiB). One `ReadChunk` makes at
most 16 upstream requests; a page with no bytes but a continuation claim,
a repeated/backwards/missing continuation, or a line count that
contradicts `next_offset` is refused immediately. Caller cancellation is
still honoured on every request.

Four distinct guarantees must not be conflated:

1. **MPM's content-addressed blob integrity.** The store keeps file bytes
   by digest and `read_file` re-hashes the stored blob on the read path;
   MPM's `verify` re-checks the manifest, file hashes, entrypoint and
   provenance. That is the integrity of the store's own identity.
2. **HAL's expected-package verification.** `Verify` is an explicit,
   stateless call: it binds the package hash and per-file digests the
   CALLER supplies. It proves the package is the one the caller expected
   only if those expected digests came from an independent receipt. The
   E2E's digests come from MPM's own `files` response, so they prove
   internal consistency, not binding to an external receipt.
3. **ReadChunk's own checks.** It validates response identity, explicit
   base64 encoding, consistent size and digest across pages, and the
   SHA-256 of the complete prefix before returning bytes. It never
   returns a partial result after a failed operation.
4. **ReadBounded's completeness guarantee.** It refuses early EOF,
   unknown or changing sizes, over-delivery and budgets above the cap;
   a read is successful only when it reached exactly the reported total.

A failed `Verify` therefore does **not** poison independent later reads:
the adapter deliberately holds no verification latch, mutable
authorisation cache or other state. Each read is independently checked
against the store's immutable per-file digest, and the CALLER decides
whether to stop after a failed verification. No global verification
subsystem is implied by this design.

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
- Reviewer should independently verify the fixed page budget and
  overfetch bound, the finite continuation loop, digest normalisation
  on both sides, response-identity checks and the stateless Verify
  contract. No HAL main merge, deployment or installation is authorised
  by this implementation.

## Review remediation (R1–R6)

The independent review of `e82e19c` returned REQUEST CHANGES. The
remediation keeps the same architecture and changes only the adapter,
the digest helper, the new regression file and this record.

- **R1:** decoupled the upstream page budget from the requested HAL range.
  Every `read_file` page now uses a FIXED 32 KiB `max_bytes` and HAL
  slices the requested bytes from the assembled prefix. Overfetch is at
  most one page, bounded by a 288 KiB temporary-prefix cap; returned
  chunks stay at 32 KiB and files at 256 KiB.
- **R2:** at most 16 upstream requests per read, with immediate refusal
  of empty-progress pages, repeated/backwards/missing continuations and
  line counts that contradict `next_offset`.
- **R3:** optional `sha256:` prefixes and case are normalised on both
  sides, including per-file digests, while upstream digests must be a
  valid 64-hex SHA-256.
- **R4:** response identity is validated: listing `skill_id`, duplicate
  paths, per-page path/offset/source, and `verified:true` with failure
  entries are refused. Fields the shipped P8 contract does not carry
  (for example `skill_id` on `read_file`) are not required.
- **R5:** unknown-action refusals are classified unsupported even when
  the backend supplies a reason; integrity refusals are not.
- **R6:** the four integrity layers and the caller's explicit-expected
  digest responsibility are stated above; no verification latch or
  stateful subsystem was introduced.

Before/after evidence: the same regression file was run at the reviewed
head in a separate persistent repro worktree and at the remediated head
(`/home/v/reviews/hal-skills-slice-002/evidence/remediation/`,
`before-remediation.log` and `after-remediation.log`). The reviewed head
failed 19 assertions (including all genuine line-crossing cases and the
unbounded empty-progress loop); the remediated head passes all of them.

Verification on the remediated head: build/vet/demo-vet/format rc 0;
`go test ./...` 25 packages ok with the real P8 binary pinned;
`go test -race` on skills/engine/session/tui rc 0; PTY suites 19/17/147/38
checks passing. No CI claim: HAL has no GitHub CI equivalent.
