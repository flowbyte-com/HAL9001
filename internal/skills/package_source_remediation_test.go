// package_source_remediation_test.go — regressions for the independent
// Slice 002 review (R1–R5).
//
// R1 uses the real merged P8 binary with disposable workspaces and
// exercises ordinary lines crossing the HAL byte boundaries. R2–R5 use
// controlled fake backends for malformed or contradictory responses that
// the real, internally consistent P8 binary does not produce.
//
// The real-package tests are explicit-env gated: the globally installed
// MPM is never assumed to contain P8.

package skills

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// remediationImport imports one package into a disposable workspace.
func remediationImport(t *testing.T, bin string, files map[string][]byte) (*Client, string) {
	t.Helper()
	ws := t.TempDir()
	root := filepath.Join(ws, "pkg")
	all := map[string][]byte{
		"SKILL.md": []byte("---\nname: remediation-pack\nversion: 1.0.0\n" +
			"description: Review remediation package.\n" +
			"when_to_use: \"Remediation checks. Triggers: \\\"remediation\\\", \\\"bridge\\\".\"\n" +
			"---\n# entrypoint\n"),
	}
	for k, v := range files {
		all[k] = v
	}
	for name, body := range all {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "skill", "import", root, "--allow-binary", "--json")
	cmd.Env = append(os.Environ(), "MPM_WORKSPACE="+ws)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("import: %v\n%s", err, strings.TrimSpace(string(out)))
	}
	return &Client{Bin: bin, Env: append(os.Environ(), "MPM_WORKSPACE="+ws)}, "skill:remediation-pack-v1.0.0"
}

// TestRemediationR1LineToByteBridge reproduces Charlie's B1 cases
// against the REAL P8 backend. Each named case must return the exact
// requested bytes; only the genuinely oversized line may be terminal.
func TestRemediationR1LineToByteBridge(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("HAL9001_MPM_BIN"))
	if bin == "" {
		t.Skip("pin a P8-capable MPM with HAL9001_MPM_BIN")
	}
	twoLines := []byte(strings.Repeat("A", 20<<10) + "\n" + strings.Repeat("B", 20<<10) + "\n")
	eleven := []byte(strings.Repeat("0123456789\n", 3000))
	near := []byte(strings.Repeat(strings.Repeat("z", 96)+"\n", 2600)) // 252 KiB
	files := map[string][]byte{
		"refs/two.md":      twoLines,
		"refs/uneven.md":   eleven,
		"refs/mid.md":      []byte(strings.Repeat("0123456789\n", 20)),
		"refs/near.md":     near,
		"refs/oversize.md": []byte(strings.Repeat("X", 40<<10) + "\nshort\n"),
		"refs/empty.md":    {},
		"refs/crlf.md":     []byte("alpha\r\nbeta\r\n"),
		"refs/utf8.md":     []byte("héllo — 世界\nsecond line\n"),
		"assets/blob.png":  []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff, '\n', 0xfe},
	}
	c, skillID := remediationImport(t, bin, files)
	src := c.PackageSource()
	ctx := context.Background()

	checkRange := func(t *testing.T, path string, body []byte, offset, limit int64) {
		t.Helper()
		chunk, total, err := src.ReadChunk(ctx, skillID, path, offset, limit)
		if err != nil {
			t.Fatalf("%s at %d..+%d: %v", path, offset, limit, err)
		}
		if total != int64(len(body)) {
			t.Fatalf("%s total = %d, want %d", path, total, len(body))
		}
		end := offset + limit
		if end > int64(len(body)) {
			end = int64(len(body))
		}
		if int64(len(chunk)) != end-offset || string(chunk) != string(body[offset:end]) {
			t.Fatalf("%s at %d..+%d: got %d bytes %q", path, offset, limit, len(chunk), chunk)
		}
	}

	t.Run("two consecutive 20 KiB lines", func(t *testing.T) {
		checkRange(t, "refs/two.md", twoLines, 0, PackageChunkDefault)
	})
	t.Run("repeated 11-byte lines crossing 32 KiB", func(t *testing.T) {
		checkRange(t, "refs/uneven.md", eleven, 0, PackageChunkDefault)
	})
	t.Run("64 bytes from byte offset 93 inside a line", func(t *testing.T) {
		checkRange(t, "refs/mid.md", files["refs/mid.md"], 93, 64)
	})
	t.Run("uneven lengths and two consecutive chunks", func(t *testing.T) {
		checkRange(t, "refs/uneven.md", eleven, 32760, 64)
		checkRange(t, "refs/uneven.md", eleven, 32824, 64)
	})
	t.Run("near 256 KiB file", func(t *testing.T) {
		checkRange(t, "refs/near.md", near, 251000, 64)
	})
	t.Run("empty file and EOF", func(t *testing.T) {
		chunk, total, err := src.ReadChunk(ctx, skillID, "refs/empty.md", 0, 64)
		if err != nil || len(chunk) != 0 || total != 0 {
			t.Fatalf("empty file: chunk=%d total=%d err=%v", len(chunk), total, err)
		}
		chunk, total, err = src.ReadChunk(ctx, skillID, "refs/crlf.md", 99, 8)
		if err != nil || len(chunk) != 0 || total != int64(len(files["refs/crlf.md"])) {
			t.Fatalf("EOF past end: chunk=%d total=%d err=%v", len(chunk), total, err)
		}
	})
	t.Run("CRLF and UTF-8 exact bytes", func(t *testing.T) {
		checkRange(t, "refs/crlf.md", files["refs/crlf.md"], 0, 64)
		checkRange(t, "refs/utf8.md", files["refs/utf8.md"], 0, 64)
	})
	t.Run("binary with embedded newline", func(t *testing.T) {
		checkRange(t, "assets/blob.png", files["assets/blob.png"], 0, 64)
	})
	t.Run("genuine oversized line is terminal", func(t *testing.T) {
		_, _, err := src.ReadChunk(ctx, skillID, "refs/oversize.md", 0, PackageChunkDefault)
		if err == nil || !strings.Contains(err.Error(), "line_too_large") {
			t.Fatalf("a genuine oversized line was not terminal: %v", err)
		}
	})
}

// remediationBackend is a controlled adapter backend. Scenarios are
// selected by the skill id so each subtest owns its binary and counter.
const remediationBackend = `#!/usr/bin/env python3
import base64, hashlib, json, os, sys
p = json.loads(sys.argv[-1]); a = p.get("action"); q = p.get("params", {})
sid = q.get("skill_id", "")
sc = sid.split(":")[1].replace("-v1", "") if ":" in sid else sid
A64 = "a"*64; B64 = "b"*64
def sha(b): return hashlib.sha256(b).hexdigest()
def emit(d): print(json.dumps(d, separators=(",", ":"))); sys.exit(0)
def refuse(reason, detail): emit({"success":False,"reason":reason,"error":detail})
def page(content, digest, size, truncated, nxt, offset=None, lines=1, path="a.md", source="skill_package", terminal=False, reason=None):
    d={"success":True,"path":path,"source":source,"sha256":digest,"size_bytes":size,
       "content":base64.b64encode(content).decode(),"encoding":"base64",
       "truncated":truncated,"offset":q.get("offset",0) if offset is None else offset,
       "lines":lines}
    if nxt is not None: d["next_offset"]=nxt
    if terminal: d["terminal"]=True; d["reason"]=reason or "line_too_large"
    emit(d)
counter = os.environ.get("COUNTER", "")
n = 0
if a == "read_file" and counter:
    try: n = int(open(counter).read() or "0")
    except Exception: n = 0
    n += 1
    open(counter,"w").write(str(n))
if sc == "unknown_reason": refuse("unknown_action", "unknown action "+a)
if a == "files":
    if sc == "files_prefix":
        digest = "sha256:" + A64.upper()
    elif sc == "malformed_digest":
        digest = "aa"
    elif sc == "genuine_mismatch":
        digest = B64
    else:
        digest = A64
    d={"success":True,"skill_id":sid,"package_hash":A64,"count":1,
       "files":[{"path":"a.md","sha256":digest,"size_bytes":6,"role":"reference"}]}
    if sc == "files_dup": d["files"].append(dict(d["files"][0]))
    if sc == "files_identity": d["skill_id"] = "skill:OTHER-v9"
    emit(d)
if a == "verify":
    v = sc not in ("verify_false",)
    d={"success":True,"skill_id":sid,"package_hash":A64,"file_count":1,"checks":["c"],"verified":v,"failures":[]}
    if sc == "verify_contradictory": d["failures"]=[{"check":"blob_content_hash","path":"a.md","detail":"bad"}]
    if sc == "verify_identity": d["skill_id"]="skill:OTHER-v9"
    if sc == "verify_prefix": d["package_hash"]="sha256:"+A64.upper()
    emit(d)
if a == "read_file":
    off = q.get("offset",0)
    if sc == "empty_progress": page(b"", sha(b"aaaaaa"), 6, True, n+1)
    if sc == "missing_next": page(b"aaaaaa", sha(b"aaaaaaaaaaaa"), 12, True, None)
    if sc == "repeated": page(b"aaaaaa", sha(b"aaaaaaaaaaaa"), 12, True, 1)
    if sc == "backwards": page(b"aaaaaa", sha(b"aaaaaaaaaaaa"), 12, True, 5 if n == 1 else 3)
    if sc == "huge_continuation": page(b"aaaaaa", sha(b"aaaaaaaaaaaa"), 12, True, 9999 if n == 1 else off+1)
    if sc == "path_mismatch": page(b"aaaaaa", sha(b"aaaaaa"), 6, False, None, path="DIFFERENT.md")
    if sc == "offset_mismatch": page(b"aaaaaa", sha(b"aaaaaa"), 6, False, None, offset=off+1)
    if sc == "source_mismatch": page(b"aaaaaa", sha(b"aaaaaa"), 6, False, None, source="other")
    if sc == "bad_next": page(b"aaaaaa", sha(b"aaaaaaaaaaaa"), 12, True, off+2, lines=1)
    if sc == "legitimate":
        parts=[b"aa",b"bb",b"cc"]
        emit_page=parts[min(n-1,2)]
        last = n >= 3
        page(emit_page, sha(b"aabbcc"), 6, not last, None if last else off+1)
    if sc == "wrong_utf8": emit({"success":True,"encoding":"utf-8","content":"hello","sha256":A64,"size_bytes":5,"truncated":False})
    if sc == "unknown_reason": refuse("unknown_action", "unknown action files")
    if sc == "refusal": refuse("content_hash_mismatch", "blob changed")
refuse("file_not_found","no such file")
`

func remediationClient(t *testing.T, scenario string) (*Client, string, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "mpm")
	if err := os.WriteFile(bin, []byte(remediationBackend), 0o700); err != nil {
		t.Fatal(err)
	}
	counter := filepath.Join(dir, "counter")
	return &Client{Bin: bin, Env: append(os.Environ(), "COUNTER="+counter)}, "skill:" + scenario + "-v1", counter
}

func readCounter(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range b {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return n
}

// TestRemediationR2RequestBoundedContinuation pins finite termination
// without relying on caller cancellation.
func TestRemediationR2RequestBoundedContinuation(t *testing.T) {
	for _, sc := range []string{"empty_progress", "repeated", "backwards", "missing_next", "huge_continuation", "bad_next"} {
		t.Run(sc, func(t *testing.T) {
			c, id, counter := remediationClient(t, sc)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, err := c.PackageSource().ReadChunk(ctx, id, "a.md", 0, 64)
			calls := readCounter(t, counter)
			if err == nil {
				t.Fatalf("%s: a malformed continuation was accepted", sc)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s: the loop was stopped only by the caller deadline after %d calls", sc, calls)
			}
			if calls > 16 {
				t.Fatalf("%s: %d requests exceeded the finite bound", sc, calls)
			}
		})
	}
	t.Run("legitimate multi-page read", func(t *testing.T) {
		c, id, _ := remediationClient(t, "legitimate")
		got, err := ReadBounded(context.Background(), c.PackageSource(), id, "a.md", 0)
		if err != nil || string(got) != "aabbcc" {
			t.Fatalf("a legitimate continuation failed: %q, %v", got, err)
		}
	})
}

// TestRemediationR3DigestRepresentation pins consistent optional-prefix
// and case normalisation plus refusal of malformed and mismatched digests.
func TestRemediationR3DigestRepresentation(t *testing.T) {
	ctx := context.Background()
	t.Run("prefixed uppercase returned digest", func(t *testing.T) {
		c, id, _ := remediationClient(t, "files_prefix")
		err := c.PackageSource().Verify(ctx, id, PackageDigest{
			PackageHash: strings.Repeat("a", 64),
			Files:       map[string]string{"a.md": strings.Repeat("a", 64)},
		})
		if err != nil {
			t.Fatalf("a supported display prefix was refused: %v", err)
		}
	})
	t.Run("malformed digest", func(t *testing.T) {
		c, id, _ := remediationClient(t, "malformed_digest")
		err := c.PackageSource().Verify(ctx, id, PackageDigest{
			PackageHash: strings.Repeat("a", 64),
			Files:       map[string]string{"a.md": strings.Repeat("a", 64)},
		})
		if err == nil {
			t.Fatal("a malformed digest was accepted")
		}
	})
	t.Run("genuine mismatch", func(t *testing.T) {
		c, id, _ := remediationClient(t, "genuine_mismatch")
		err := c.PackageSource().Verify(ctx, id, PackageDigest{
			PackageHash: strings.Repeat("a", 64),
			Files:       map[string]string{"a.md": strings.Repeat("a", 64)},
		})
		if err == nil {
			t.Fatal("a genuine file digest mismatch was accepted")
		}
	})
}

// TestRemediationR4ResponseIdentity pins identity and consistency checks
// on successful responses.
func TestRemediationR4ResponseIdentity(t *testing.T) {
	ctx := context.Background()
	for _, sc := range []string{"path_mismatch", "offset_mismatch", "source_mismatch"} {
		t.Run("read_"+sc, func(t *testing.T) {
			c, id, _ := remediationClient(t, sc)
			if _, _, err := c.PackageSource().ReadChunk(ctx, id, "a.md", 0, 64); err == nil {
				t.Fatalf("%s: a contradictory read response was accepted", sc)
			}
		})
	}
	for _, sc := range []string{"files_identity", "files_dup", "verify_identity", "verify_contradictory"} {
		t.Run(sc, func(t *testing.T) {
			c, id, _ := remediationClient(t, sc)
			want := PackageDigest{PackageHash: strings.Repeat("a", 64),
				Files: map[string]string{"a.md": strings.Repeat("a", 64)}}
			if sc == "files_identity" || sc == "files_dup" {
				if _, err := c.PackageSource().ListFiles(ctx, id); err == nil {
					t.Fatalf("%s: a contradictory listing was accepted", sc)
				}
			} else if err := c.PackageSource().Verify(ctx, id, want); err == nil {
				t.Fatalf("%s: a contradictory verification was accepted", sc)
			}
		})
	}
}

// TestRemediationR5UnsupportedWithReason pins unsupported-action
// classification when the backend populates a reason field.
func TestRemediationR5UnsupportedWithReason(t *testing.T) {
	c, id, _ := remediationClient(t, "unknown_reason")
	ctx := context.Background()
	if _, err := c.PackageSource().ListFiles(ctx, id); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("unknown action with a reason was not unsupported: %v", err)
	}
	if err := c.PackageSource().Verify(ctx, id, PackageDigest{PackageHash: strings.Repeat("a", 64)}); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("unknown verify action with a reason was not unsupported: %v", err)
	}
	// An ordinary integrity refusal must NOT be reclassified.
	c2, id2, _ := remediationClient(t, "refusal")
	if _, _, err := c2.PackageSource().ReadChunk(ctx, id2, "a.md", 0, 64); errors.Is(err, ErrPackageUnsupported) || err == nil {
		t.Fatalf("an integrity refusal was misclassified: %v", err)
	}
}

// TestRemediationVerifyThenReadIsIndependent documents R6's accurate
// contract: Verify is explicit and stateless; a failed Verify does not
// install a global latch, and each read is verified against the store.
func TestRemediationVerifyThenReadIsIndependent(t *testing.T) {
	c, id, _ := remediationClient(t, "legitimate")
	ctx := context.Background()
	bad := PackageDigest{PackageHash: strings.Repeat("0", 64)}
	if err := c.PackageSource().Verify(ctx, id, bad); err == nil {
		t.Fatal("a wrong expected digest verified")
	}
	chunk, err := ReadBounded(ctx, c.PackageSource(), id, "a.md", 0)
	if err != nil || string(chunk) != "aabbcc" {
		t.Fatalf("an independent verified read was blocked: %q, %v", chunk, err)
	}
}
