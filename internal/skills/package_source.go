// package_source.go — the production PackageSource adapter over the
// shipped MPM P8 read-only package operations.
//
// Slice 002 replaces the test doubles with a real adapter. It speaks
// the same `mpm call mpm_skills --payload ...` transport as the ordinary
// skill client, using ONLY the three read-only actions P8 delivered:
//
//	files      — package file METADATA (path, sha256, size, role)
//	read_file  — one file's bytes, progressively, with explicit encoding
//	verify     — the store's authoritative integrity report
//
// There is deliberately no import/export action, no filesystem-path
// parameter exposed to agents and no write/execute operation here. Skill
// IDs and file paths are store identifiers, not host paths; they are
// validated before being sent.
//
// # Line-to-byte bridge
//
// HAL's PackageSource counts BYTES; MPM's read_file counts LINES and
// applies max_bytes at whole-line boundaries. The upstream page budget is
// therefore FIXED at PackageChunkDefault and is never shrunk to the
// remaining HAL byte range: a shrinking budget can turn an ordinary line
// that merely crosses the requested boundary into a terminal
// line_too_large response. HAL pages with MPM's own next_offset, assembles
// a bounded prefix, and slices the requested byte range only afterwards.
// Overfetch is bounded by at most one upstream page; the temporary prefix
// is capped at maxUpstreamPrefix. A first line larger than the page budget
// is a genuine upstream terminal refusal and is propagated as such.
//
// Every read is request-bounded as well as byte-bounded. Refusals and
// contradictory responses fail closed; no partial result is returned
// after a failed operation. Verify is explicit and stateless: a failed
// Verify never installs a global latch or suppresses an independent read.

package skills

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// packageUpstreamPageBudget is the FIXED max_bytes of every read_file
	// page. It is the HAL chunk size, not the remaining requested byte
	// range: MPM returns whole lines, so the two must be decoupled.
	packageUpstreamPageBudget = PackageChunkDefault
	// maxPackageReadPages bounds the requests one ReadChunk may make,
	// independently of the caller's context. Eight 32 KiB pages cover the
	// 256 KiB maximum assembled file; sixteen leaves headroom without
	// allowing an unbounded malformed continuation loop.
	maxPackageReadPages = 16
	// maxUpstreamPrefix is the hard temporary-memory bound: the largest
	// assembled file plus at most one overfetched page.
	maxUpstreamPrefix = MaxPackageReadTotal + packageUpstreamPageBudget
)

// MPMPackageSource implements PackageSource against a P8-capable MPM.
type MPMPackageSource struct {
	client *Client
}

var _ PackageSource = (*MPMPackageSource)(nil)

// NewMPMPackageSource binds the progressive-read interface to an
// existing skill client. The client's binary, environment and timeout
// are reused, so the package path cannot silently talk to a different
// store from discovery and entrypoint loading.
func NewMPMPackageSource(c *Client) *MPMPackageSource {
	return &MPMPackageSource{client: c}
}

// PackageSource returns the production package source bound to this
// client. It never opens a package by itself: the caller must name a
// skill id and a package-relative path, and every read stays bounded.
func (c *Client) PackageSource() PackageSource {
	return NewMPMPackageSource(c)
}

// mpmPackageEnvelope is the common part of the three P8 responses.
type mpmPackageEnvelope struct {
	Success bool   `json:"success"`
	Reason  string `json:"reason"`
	Error   string `json:"error"`
}

// mpmFileMetadata is one entry of the `files` response.
type mpmFileMetadata struct {
	Path      string      `json:"path"`
	SHA256    string      `json:"sha256"`
	SizeBytes json.Number `json:"size_bytes"`
	Role      string      `json:"role"`
}

type mpmFilesResponse struct {
	mpmPackageEnvelope
	SkillID     string            `json:"skill_id"`
	PackageHash string            `json:"package_hash"`
	Count       int               `json:"count"`
	Files       []mpmFileMetadata `json:"files"`
}

type mpmReadResponse struct {
	mpmPackageEnvelope
	Path       string      `json:"path"`
	SHA256     string      `json:"sha256"`
	SizeBytes  json.Number `json:"size_bytes"`
	Content    string      `json:"content"`
	Encoding   string      `json:"encoding"`
	Truncated  bool        `json:"truncated"`
	Offset     int         `json:"offset"`
	NextOffset *int        `json:"next_offset"`
	Terminal   bool        `json:"terminal"`
	Lines      int         `json:"lines"`
	Source     string      `json:"source"`
}

type mpmVerifyFailure struct {
	Check  string `json:"check"`
	Path   string `json:"path"`
	Detail string `json:"detail"`
}

type mpmVerifyResponse struct {
	mpmPackageEnvelope
	SkillID     string             `json:"skill_id"`
	PackageHash string             `json:"package_hash"`
	FileCount   int                `json:"file_count"`
	Verified    bool               `json:"verified"`
	Checks      []string           `json:"checks"`
	Failures    []mpmVerifyFailure `json:"failures"`
}

// call sends one read-only action through the client's existing transport
// and decodes the response. A refusal is an error, never an empty
// successful result: callers must not mistake "no answer" for "verified".
func (s *MPMPackageSource) call(ctx context.Context, action string, params map[string]any, out any) error {
	if s == nil || s.client == nil {
		return ErrPackageUnsupported
	}
	payload, err := json.Marshal(map[string]any{"action": action, "params": params})
	if err != nil {
		return fmt.Errorf("skills: encode the %s request: %w", action, err)
	}
	raw, err := s.client.call(ctx, string(payload))
	if err != nil {
		return err
	}
	var envelope mpmPackageEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("skills: unreadable %s response: %w", action, err)
	}
	if !envelope.Success {
		detail := strings.TrimSpace(envelope.Error)
		if detail == "" {
			detail = "no diagnostic returned"
		}
		// An unsupported operation is distinguishable even when the
		// backend also supplies a reason (N6). Integrity failures and
		// other package refusals are never reclassified as unsupported.
		lower := strings.ToLower(detail + " " + envelope.Reason)
		if strings.Contains(lower, "unknown action") ||
			strings.Contains(lower, "unknown_action") ||
			strings.Contains(lower, "unsupported_action") {
			return fmt.Errorf("%w: MPM has no %s action: %s", ErrPackageUnsupported, action, detail)
		}
		if envelope.Reason != "" {
			detail = envelope.Reason + ": " + detail
		}
		return fmt.Errorf("%w: mpm_skills %s refused: %s", ErrPackageUnavailable, action, detail)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("skills: unreadable %s result: %w", action, err)
	}
	return nil
}

// validPackagePath rejects anything that could be mistaken for a host
// path. MPM validates the same canonical form on its side; HAL repeats
// the check so no host path can be forwarded even by a buggy caller.
func validPackagePath(path string) bool {
	if path == "" || strings.TrimSpace(path) != path ||
		strings.HasPrefix(path, "/") || strings.Contains(path, "\\") ||
		strings.Contains(path, ":") {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// normalizeDigest strips MPM's optional display prefix and folds case.
// It is applied to BOTH expected and returned digests, including
// per-file digests, and never silently accepts an empty value.
func normalizeDigest(value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	return strings.TrimPrefix(v, "sha256:")
}

// validUpstreamDigest validates the representation M8 actually emits:
// a lowercase (or prefixed/case-folded) 64-hex SHA-256. Malformed values
// are refused rather than compared and maybe accepted by accident.
func validUpstreamDigest(value string) (string, bool) {
	v := normalizeDigest(value)
	if len(v) != sha256.Size*2 {
		return "", false
	}
	for _, c := range v {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return v, true
}

// identityMatches checks that a response belongs to the requested skill
// when the upstream response names one. MPM P8 always names it; an
// absent field is tolerated for older fixtures.
func identityMatches(got, want string) bool {
	return strings.TrimSpace(got) == "" || got == want
}

// ListFiles lists package metadata only; no file bytes are returned.
func (s *MPMPackageSource) ListFiles(ctx context.Context, skillID string) ([]PackageFile, error) {
	if strings.TrimSpace(skillID) == "" {
		return nil, fmt.Errorf("%w: a skill id is required", ErrPackageUnavailable)
	}
	var response mpmFilesResponse
	if err := s.call(ctx, "files", map[string]any{"skill_id": skillID}, &response); err != nil {
		return nil, err
	}
	if !identityMatches(response.SkillID, skillID) {
		return nil, fmt.Errorf("%w: the listing names skill %q, want %q", ErrPackageUnavailable, response.SkillID, skillID)
	}
	if response.PackageHash != "" {
		if _, ok := validUpstreamDigest(response.PackageHash); !ok {
			return nil, fmt.Errorf("%w: the listing carries a malformed package digest", ErrPackageUnavailable)
		}
	}
	if response.Count > 0 && response.Count != len(response.Files) {
		return nil, fmt.Errorf("%w: the listing says %d files but carries %d", ErrPackageUnavailable, response.Count, len(response.Files))
	}
	out := make([]PackageFile, 0, len(response.Files))
	seen := make(map[string]bool, len(response.Files))
	for _, f := range response.Files {
		if !validPackagePath(f.Path) {
			return nil, fmt.Errorf("%w: MPM listed an invalid package path %q", ErrPackageUnavailable, f.Path)
		}
		if seen[f.Path] {
			return nil, fmt.Errorf("%w: MPM listed %q twice", ErrPackageUnavailable, f.Path)
		}
		seen[f.Path] = true
		sum, ok := validUpstreamDigest(f.SHA256)
		if !ok {
			return nil, fmt.Errorf("%w: MPM listed a malformed digest for %q", ErrPackageUnavailable, f.Path)
		}
		size := int64(-1)
		if f.SizeBytes.String() != "" {
			if n, err := f.SizeBytes.Int64(); err == nil && n >= 0 {
				size = n
			} else {
				return nil, fmt.Errorf("%w: MPM listed a malformed size for %q", ErrPackageUnavailable, f.Path)
			}
		}
		out = append(out, PackageFile{
			Path:   f.Path,
			SHA256: sum,
			Size:   size,
			Role:   strings.TrimSpace(f.Role),
		})
	}
	return out, nil
}

// ReadChunk returns at most limit bytes of one file from a BYTE offset,
// together with the file's total size. The upstream page budget is FIXED;
// the requested byte range is sliced only after the bounded prefix is
// assembled.
func (s *MPMPackageSource) ReadChunk(ctx context.Context, skillID, path string, offset, limit int64) ([]byte, int64, error) {
	if strings.TrimSpace(skillID) == "" || !validPackagePath(path) {
		return nil, 0, fmt.Errorf("%w: invalid package selector", ErrPackageUnavailable)
	}
	if offset < 0 || limit <= 0 {
		return nil, 0, fmt.Errorf("skills: invalid chunk range %d..+%d", offset, limit)
	}
	if limit > PackageChunkDefault {
		limit = PackageChunkDefault
	}
	if offset > MaxPackageReadTotal || limit > MaxPackageReadTotal-offset {
		return nil, 0, fmt.Errorf("skills: chunk range %d..+%d exceeds the %d-byte maximum", offset, limit, MaxPackageReadTotal)
	}
	target := offset + limit

	var (
		prefix     []byte
		wantSum    string
		wantTotal  int64 = -1
		lineOffset int
	)
	completed := false
	for page := 0; page < maxPackageReadPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		var response mpmReadResponse
		params := map[string]any{
			"skill_id":  skillID,
			"path":      path,
			"raw":       true,
			"max_bytes": packageUpstreamPageBudget, // FIXED, never the residual range
		}
		if lineOffset > 0 {
			params["offset"] = lineOffset
		}
		if err := s.call(ctx, "read_file", params, &response); err != nil {
			return nil, 0, err
		}
		if response.Terminal {
			// The genuine upstream terminal result: nothing is served.
			reason := response.Reason
			if reason == "" {
				reason = "terminal_read_failure"
			}
			return nil, 0, fmt.Errorf("%w: %s for %q", ErrPackageUnavailable, reason, path)
		}
		// read_file does not carry skill_id in the shipped contract;
		// its identity is the requested path and the source marker.
		if response.Path != path || (response.Source != "" && response.Source != "skill_package") {
			return nil, 0, fmt.Errorf("%w: a read response contradicts its request", ErrPackageUnavailable)
		}
		if response.Offset != lineOffset {
			return nil, 0, fmt.Errorf("%w: %q answered at line %d, requested %d", ErrPackageUnavailable, path, response.Offset, lineOffset)
		}
		if response.Encoding != "base64" {
			return nil, 0, fmt.Errorf("%w: unexpected %q encoding for %q", ErrPackageUnavailable, response.Encoding, path)
		}
		pageBytes, err := base64.StdEncoding.DecodeString(response.Content)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: invalid base64 for %q: %v", ErrPackageUnavailable, path, err)
		}
		total, err := response.SizeBytes.Int64()
		if err != nil || total < 0 || total > MaxPackageReadTotal {
			return nil, 0, fmt.Errorf("%w: %q reported an unusable size", ErrPackageUnavailable, path)
		}
		sum, ok := validUpstreamDigest(response.SHA256)
		if !ok {
			return nil, 0, fmt.Errorf("%w: %q reported a malformed digest", ErrPackageUnavailable, path)
		}
		if wantTotal < 0 {
			wantTotal, wantSum = total, sum
		} else if total != wantTotal || sum != wantSum {
			return nil, 0, fmt.Errorf("%w: %q changed mid-read", ErrPackageUnavailable, path)
		}
		if int64(len(pageBytes)) > packageUpstreamPageBudget {
			return nil, 0, fmt.Errorf("%w: MPM delivered %d bytes for a %d-byte page", ErrPackageUnavailable, len(pageBytes), packageUpstreamPageBudget)
		}
		if response.Truncated && len(pageBytes) == 0 {
			// A continuation claim with no bytes can spin forever;
			// refuse it here instead of relying on caller cancellation.
			return nil, 0, fmt.Errorf("%w: %q claimed progress without bytes", ErrPackageUnavailable, path)
		}
		prefix = append(prefix, pageBytes...)
		if int64(len(prefix)) > wantTotal || int64(len(prefix)) > maxUpstreamPrefix {
			return nil, 0, fmt.Errorf("%w: %q delivered more bytes than reported", ErrPackageUnavailable, path)
		}
		if !response.Truncated {
			// A complete read is checked against the store's own digest
			// before ANY byte is returned to the caller.
			if int64(len(prefix)) != wantTotal {
				return nil, 0, fmt.Errorf("%w: %q ended at %d of %d bytes", ErrPackageUnavailable, path, len(prefix), wantTotal)
			}
			if got := sha256.Sum256(prefix); hex.EncodeToString(got[:]) != wantSum {
				return nil, 0, fmt.Errorf("%w: %q digest mismatch", ErrPackageUnavailable, path)
			}
			completed = true
			break
		}
		if response.NextOffset == nil || *response.NextOffset <= lineOffset {
			return nil, 0, fmt.Errorf("%w: %q did not advance its continuation", ErrPackageUnavailable, path)
		}
		if response.Lines > 0 && *response.NextOffset != lineOffset+response.Lines {
			return nil, 0, fmt.Errorf("%w: %q continuation does not match its line count", ErrPackageUnavailable, path)
		}
		lineOffset = *response.NextOffset
	}
	if !completed {
		return nil, 0, fmt.Errorf("%w: %q exceeded %d bounded read requests", ErrPackageUnavailable, path, maxPackageReadPages)
	}

	if offset >= int64(len(prefix)) {
		return nil, wantTotal, nil
	}
	end := target
	if end > int64(len(prefix)) {
		end = int64(len(prefix))
	}
	chunk := make([]byte, end-offset)
	copy(chunk, prefix[offset:end])
	return chunk, wantTotal, nil
}

// Verify asks MPM for its authoritative integrity result, binds the
// package identity the caller expects, and compares listed file digests
// with the expected record. It returns no content on any path and holds
// no verification state: the caller is responsible for calling Verify
// explicitly and for supplying the expected digests.
func (s *MPMPackageSource) Verify(ctx context.Context, skillID string, want PackageDigest) error {
	if strings.TrimSpace(skillID) == "" {
		return fmt.Errorf("%w: a skill id is required", ErrPackageUnavailable)
	}
	if want.PackageHash == "" && len(want.Files) == 0 {
		return fmt.Errorf("skills: nothing to verify against")
	}
	var response mpmVerifyResponse
	if err := s.call(ctx, "verify", map[string]any{"skill_id": skillID}, &response); err != nil {
		return err
	}
	if !identityMatches(response.SkillID, skillID) {
		return fmt.Errorf("%w: verification names skill %q, want %q", ErrPackageUnavailable, response.SkillID, skillID)
	}
	if !response.Verified || len(response.Failures) > 0 {
		checks := make([]string, 0, len(response.Failures))
		for _, f := range response.Failures {
			checks = append(checks, f.Check)
		}
		if len(checks) == 0 {
			checks = append(checks, "unreported_integrity_failure")
		}
		return fmt.Errorf("%w: MPM verify failed: %s", ErrPackageUnavailable, strings.Join(checks, ", "))
	}
	gotHash, ok := validUpstreamDigest(response.PackageHash)
	if !ok {
		return fmt.Errorf("%w: MPM verify returned a malformed package digest", ErrPackageUnavailable)
	}
	if want.PackageHash != "" && gotHash != normalizeDigest(want.PackageHash) {
		return fmt.Errorf("%w: package hash mismatch", ErrPackageUnavailable)
	}
	if len(want.Files) == 0 {
		return nil
	}
	files, err := s.ListFiles(ctx, skillID)
	if err != nil {
		return err
	}
	if response.FileCount > 0 && response.FileCount != len(files) {
		return fmt.Errorf("%w: verify says %d files, the listing has %d", ErrPackageUnavailable, response.FileCount, len(files))
	}
	return VerifyPackageDigest(files, want)
}
