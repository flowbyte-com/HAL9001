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
// HAL's byte-oriented PackageSource and MPM's line-oriented read API are
// bridged by paging with MPM's own `next_offset` (a LINE index) while
// accumulating raw bytes, then slicing the requested BYTE range. Every
// page is bounded by `max_bytes` and the assembled prefix by
// MaxPackageReadTotal, so no call can inline a whole package into a
// request. A terminal `line_too_large` response and any integrity refusal
// fail closed: there is no fallback that serves unverified bytes.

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
		if envelope.Reason != "" {
			detail = envelope.Reason + ": " + detail
		} else if strings.Contains(strings.ToLower(detail), "unknown action") {
			return fmt.Errorf("%w: MPM has no %s action: %s", ErrPackageUnsupported, action, detail)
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

// ListFiles lists package metadata only; no file bytes are returned.
func (s *MPMPackageSource) ListFiles(ctx context.Context, skillID string) ([]PackageFile, error) {
	if strings.TrimSpace(skillID) == "" {
		return nil, fmt.Errorf("%w: a skill id is required", ErrPackageUnavailable)
	}
	var response mpmFilesResponse
	if err := s.call(ctx, "files", map[string]any{"skill_id": skillID}, &response); err != nil {
		return nil, err
	}
	out := make([]PackageFile, 0, len(response.Files))
	for _, f := range response.Files {
		if !validPackagePath(f.Path) {
			return nil, fmt.Errorf("%w: MPM listed an invalid package path %q", ErrPackageUnavailable, f.Path)
		}
		size := int64(-1)
		if f.SizeBytes.String() != "" {
			if n, err := f.SizeBytes.Int64(); err == nil {
				size = n
			}
		}
		out = append(out, PackageFile{
			Path:   f.Path,
			SHA256: strings.TrimSpace(f.SHA256),
			Size:   size,
			Role:   strings.TrimSpace(f.Role),
		})
	}
	return out, nil
}

// ReadChunk returns at most limit bytes of one file from a BYTE offset,
// together with the file's total size. MPM pages by LINE; the adapter
// follows MPM's own next_offset and slices the requested byte range from
// the bounded prefix it assembled.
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
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		budget := target - int64(len(prefix))
		if budget > MaxPackageReadTotal-int64(len(prefix)) {
			budget = MaxPackageReadTotal - int64(len(prefix))
		}
		if budget <= 0 {
			break
		}
		var response mpmReadResponse
		params := map[string]any{
			"skill_id":  skillID,
			"path":      path,
			"raw":       true,
			"max_bytes": budget,
		}
		if lineOffset > 0 {
			params["offset"] = lineOffset
		}
		if err := s.call(ctx, "read_file", params, &response); err != nil {
			return nil, 0, err
		}
		if response.Terminal {
			// The one result that forbids resuming. Serve nothing.
			reason := response.Reason
			if reason == "" {
				reason = "terminal_read_failure"
			}
			return nil, 0, fmt.Errorf("%w: %s for %q", ErrPackageUnavailable, reason, path)
		}
		if response.Encoding != "base64" {
			return nil, 0, fmt.Errorf("%w: unexpected %q encoding for %q", ErrPackageUnavailable, response.Encoding, path)
		}
		page, err := base64.StdEncoding.DecodeString(response.Content)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: invalid base64 for %q: %v", ErrPackageUnavailable, path, err)
		}
		total, err := response.SizeBytes.Int64()
		if err != nil || total < 0 {
			return nil, 0, fmt.Errorf("%w: %q reported no size", ErrPackageUnavailable, path)
		}
		sum := normalizeDigest(response.SHA256)
		if sum == "" {
			return nil, 0, fmt.Errorf("%w: %q reported no digest", ErrPackageUnavailable, path)
		}
		if wantTotal < 0 {
			wantTotal, wantSum = total, sum
		} else if total != wantTotal || sum != wantSum {
			return nil, 0, fmt.Errorf("%w: %q changed mid-read", ErrPackageUnavailable, path)
		}
		if int64(len(page)) > budget {
			return nil, 0, fmt.Errorf("%w: MPM delivered %d bytes for a %d-byte budget", ErrPackageUnavailable, len(page), budget)
		}
		prefix = append(prefix, page...)
		if int64(len(prefix)) > wantTotal || int64(len(prefix)) > MaxPackageReadTotal {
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
			break
		}
		if response.NextOffset == nil || *response.NextOffset <= lineOffset {
			return nil, 0, fmt.Errorf("%w: %q did not advance its continuation", ErrPackageUnavailable, path)
		}
		lineOffset = *response.NextOffset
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
// with the expected record. It returns no content on any path.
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
	if !response.Verified {
		checks := make([]string, 0, len(response.Failures))
		for _, f := range response.Failures {
			checks = append(checks, f.Check)
		}
		if len(checks) == 0 {
			checks = append(checks, "unreported_integrity_failure")
		}
		return fmt.Errorf("%w: MPM verify failed: %s", ErrPackageUnavailable, strings.Join(checks, ", "))
	}
	gotHash := normalizeDigest(response.PackageHash)
	if gotHash == "" {
		return fmt.Errorf("%w: MPM verify returned no package digest", ErrPackageUnavailable)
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
	return VerifyPackageDigest(files, want)
}

// normalizeDigest strips the optional display prefix MPM uses in some
// diagnostics. Both sides are trimmed; an empty digest stays empty and
// is refused by the callers above.
func normalizeDigest(value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	return strings.TrimPrefix(v, "sha256:")
}
