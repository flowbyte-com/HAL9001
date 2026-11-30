// package_e2e_p8_test.go — Slice 002: the deferred real-package E2E.
//
// This test is the counterpart of the fixture-only packaged test in
// package_e2e_test.go. It needs a P8-capable MPM binary
// (HAL9001_MPM_BIN / MPM_BIN / PATH) and uses a disposable MPM_WORKSPACE
// for the import and every client call. The operator's store is never
// read or written.
//
// It exercises the PRODUCTION PackageSource adapter over the shipped
// read-only actions: files, read_file and verify. No fixture answers for
// MPM here, and no read bypasses verification.

package skills

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// p8MPMBinary resolves a P8-capable MPM. When the operator pins a binary
// with HAL9001_MPM_BIN the test REQUIRES it: an incompatible backend is
// a test failure, not a silent skip.
func p8MPMBinary(t *testing.T) string {
	t.Helper()
	bin := strings.TrimSpace(os.Getenv("HAL9001_MPM_BIN"))
	if bin == "" {
		bin = strings.TrimSpace(os.Getenv("MPM_BIN"))
	}
	if bin == "" {
		// The globally installed MPM is not assumed to contain P8.
		// Pin a verified P8 build explicitly when running this test.
		t.Skip("pin a P8-capable MPM with HAL9001_MPM_BIN to run the real-package E2E")
	}
	if info, err := os.Stat(bin); err != nil || info.IsDir() {
		t.Fatalf("MPM binary %q is unavailable: %v", bin, err)
	}
	return bin
}

// p8PackageWorkspace builds a real multi-file package and imports it
// into a disposable workspace through MPM's own CLI.
func p8PackageWorkspace(t *testing.T, bin string) (ws, skillID string) {
	t.Helper()
	ws = t.TempDir()
	root := filepath.Join(ws, "pkg")
	dirs := []string{"references", "assets"}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"SKILL.md": "---\nname: hal-p8-pack\nversion: 1.0.0\n" +
			"description: A real multi-file package for the Slice 002 end-to-end test.\n" +
			"when_to_use: \"Reviewing a diff. Triggers: \\\"hal p8 review\\\", \\\"hal p8 pack\\\".\"\n" +
			"---\n# Review pack\n\nOnly the entrypoint was loaded.\n",
		"references/note.md": "alpha\nbeta\ngamma\ndelta\n",
		"references/huge.md": strings.Repeat("x", 40<<10) + "\nshort line\n",
		"assets/blob.png":    string([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff, '\n', 'b'}),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "skill", "import", root, "--allow-binary", "--json")
	cmd.Env = append(os.Environ(), "MPM_WORKSPACE="+ws)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("import the package with %s: %v\n%s", bin, err, strings.TrimSpace(string(out)))
	}
	return ws, "skill:hal-p8-pack-v1.0.0"
}

// TestRealP8PackageEndToEnd is the deferred end-to-end test, enabled
// against the delivered MPM P8 implementation.
func TestRealP8PackageEndToEnd(t *testing.T) {
	bin := p8MPMBinary(t)
	ws, skillID := p8PackageWorkspace(t, bin)
	env := append(os.Environ(), "MPM_WORKSPACE="+ws)
	c := &Client{Bin: bin, Env: env}
	ctx := context.Background()

	// Discovery and entrypoint loading are unchanged: the package
	// identity is carried for attribution, and supporting bytes are not
	// loaded by discovery or an ordinary read.
	entries, err := c.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, e := range entries {
		if e.ID == skillID {
			found = true
		}
	}
	if !found {
		t.Fatalf("the real package was not discovered: %+v", entries)
	}
	skill, err := c.Read(ctx, "hal-p8-pack")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if skill.Package == nil || skill.Package.SkillID != skillID ||
		skill.Package.Entrypoint != "SKILL.md" || skill.Package.PackageHash == "" {
		t.Fatalf("package identity was lost: %+v", skill.Package)
	}
	if skill.Package.EntrypointSHA256 == "" {
		t.Fatal("no entrypoint digest was preserved")
	}
	if strings.Contains(skill.Body, "alpha\nbeta") {
		t.Fatal("supporting-file bytes leaked into the entrypoint body")
	}

	source := c.PackageSource()
	files, err := source.ListFiles(ctx, skillID)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	byPath := map[string]PackageFile{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	for _, want := range []string{"SKILL.md", "references/note.md", "references/huge.md", "assets/blob.png"} {
		f, ok := byPath[want]
		if !ok {
			t.Fatalf("the real listing omitted %q: %+v", want, files)
		}
		if f.SHA256 == "" || f.Size <= 0 {
			t.Fatalf("incomplete metadata for %q: %+v", want, f)
		}
	}

	// Bind both the package identity and every listed file digest.
	want := PackageDigest{PackageHash: skill.Package.PackageHash, Files: map[string]string{}}
	for _, f := range files {
		want.Files[f.Path] = f.SHA256
	}
	if err := source.Verify(ctx, skillID, want); err != nil {
		t.Fatalf("Verify against the real package: %v", err)
	}
	wrongHash := want
	wrongHash.PackageHash = strings.Repeat("0", 64)
	if err := source.Verify(ctx, skillID, wrongHash); err == nil {
		t.Fatal("a wrong package digest was accepted")
	}
	missing := want
	missing.Files = map[string]string{"references/absent.md": strings.Repeat("a", 64)}
	if err := source.Verify(ctx, skillID, missing); err == nil {
		t.Fatal("a missing package member was accepted")
	}

	// Bounded text read with continuation, byte-exact.
	note, err := ReadBounded(ctx, source, skillID, "references/note.md", 0)
	if err != nil {
		t.Fatalf("ReadBounded(note): %v", err)
	}
	if string(note) != "alpha\nbeta\ngamma\ndelta\n" {
		t.Fatalf("note bytes differ: %q", note)
	}
	// A narrow budget fails closed rather than silently serving a prefix.
	if _, err := ReadBounded(ctx, source, skillID, "references/note.md", 8); err == nil {
		t.Fatal("a truncated read was reported complete")
	}

	// Binary asset over the explicit base64 transport.
	binary, err := ReadBounded(ctx, source, skillID, "assets/blob.png", 0)
	if err != nil {
		t.Fatalf("ReadBounded(binary): %v", err)
	}
	if string(binary) != string([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff, '\n', 'b'}) {
		t.Fatalf("binary bytes differ: %x", binary)
	}

	// Terminal oversized-line result: nothing is served and resuming
	// cannot help.
	if _, _, err := source.ReadChunk(ctx, skillID, "references/huge.md", 0, PackageChunkDefault); err == nil ||
		!strings.Contains(err.Error(), "line_too_large") {
		t.Fatalf("the oversized line was not terminal: %v", err)
	}

	// A host path or an absent member is refused; no fallback content.
	if _, _, err := source.ReadChunk(ctx, skillID, "../SKILL.md", 0, 16); err == nil {
		t.Fatal("a host-style path was accepted")
	}
	if _, _, err := source.ReadChunk(ctx, skillID, "references/absent.md", 0, 16); err == nil {
		t.Fatal("a missing member was accepted")
	}

	// Mutate one stored blob in the DISPOSABLE workspace only. Both
	// verification and reads must refuse the damaged package.
	db := filepath.Join(ws, "src", "db", "mpm.db")
	script := `import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
con.execute("UPDATE skill_package_blobs SET content=? WHERE sha256=?", (b"tampered bytes", sys.argv[2]))
con.commit()
print(con.total_changes)`
	cmd := exec.Command("python3", "-c", script, db, byPath["references/note.md"].SHA256)
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("corrupt the disposable blob: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if err := source.Verify(ctx, skillID, want); err == nil {
		t.Fatal("verification accepted a corrupted package")
	}
	if _, err := ReadBounded(ctx, source, skillID, "references/note.md", 0); err == nil {
		t.Fatal("a read served bytes from a corrupted package")
	}
}

// TestP8BackendCompatibilityFailsClosed proves an MPM that does not
// expose the P8 actions is reported as unsupported: no fixture, cache or
// legacy answer is substituted for the missing operations.
func TestP8BackendCompatibilityFailsClosed(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "mpm")
	script := `#!/bin/sh
case "$*" in
*'"action":"list"'*) printf '%s\n' '{"success":true,"skills":[]}' ;;
*'"action":"read"'*) printf '%s\n' '{"success":true,"name":"legacy","body":"legacy body"}' ;;
*) printf '%s\n' '{"success":false,"error":"unknown action"}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := &Client{Bin: bin}
	source := c.PackageSource()
	ctx := context.Background()
	if _, err := source.ListFiles(ctx, "skill:legacy-v1.0.0"); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("an incompatible backend was not reported unsupported: %v", err)
	}
	if err := source.Verify(ctx, "skill:legacy-v1.0.0", PackageDigest{PackageHash: strings.Repeat("a", 64)}); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("an incompatible backend verified: %v", err)
	}
	if _, _, err := source.ReadChunk(ctx, "skill:legacy-v1.0.0", "SKILL.md", 0, 16); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("an incompatible backend served bytes: %v", err)
	}
}

// TestP8BackendUnavailableFailsClosed proves an unreachable MPM is not
// silently replaced with fixture content on the package path.
func TestP8BackendUnavailableFailsClosed(t *testing.T) {
	c := &Client{Bin: filepath.Join(t.TempDir(), "does-not-exist")}
	source := c.PackageSource()
	ctx := context.Background()
	if _, err := source.ListFiles(ctx, "skill:any-v1.0.0"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an unavailable backend was not reported: %v", err)
	}
	if _, err := ReadBounded(ctx, source, "skill:any-v1.0.0", "SKILL.md", 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an unavailable backend served bytes: %v", fmt.Sprint(err))
	}
}
