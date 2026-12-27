package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wakilmesh/internal/files"
)

// maestro file-import: registers a local file as a canonical
// artifact version, idempotently, refusing oversize, excluded
// types, escaping names, and symlinks before anything is stored.
func TestFileImportCommand(t *testing.T) {
	c := newCLI(t)
	note := filepath.Join(c.dir, "note.mp3")
	if err := os.WriteFile(note, []byte("synthetic audio bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := c.mustRun("file-import", "--db", c.db, "--artifact", "voice-1",
		"--path", note, "--reason", "customer voice note for transcription",
		"--idempotency-key", "imp-1")
	if !strings.Contains(out, "voice-1 v1") || !strings.Contains(out, "imported canonical") {
		t.Fatalf("import output: %s", out)
	}
	// Default name is the file base name; file-show reads it back.
	out = c.mustRun("file-show", "--db", c.db, "--artifact", "voice-1")
	if !strings.Contains(out, `"note.mp3"`) || !strings.Contains(out, "canonical=v1") ||
		!strings.Contains(out, "accepted") {
		t.Fatalf("file-show after import: %s", out)
	}
	// Same key + same content: already imported, still v1 only.
	out = c.mustRun("file-import", "--db", c.db, "--artifact", "voice-1",
		"--path", note, "--reason", "retry", "--idempotency-key", "imp-1")
	if !strings.Contains(out, "already imported") {
		t.Fatalf("idempotent retry output: %s", out)
	}
	out = c.mustRun("file-list", "--db", c.db)
	if strings.Count(out, "voice-1") != 1 || strings.Contains(out, "v2") {
		t.Fatalf("registry after retry: %s", out)
	}
	// Same key, different content: refused, exit non-zero.
	other := filepath.Join(c.dir, "other.mp3")
	if err := os.WriteFile(other, []byte("different bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("file-import", "--db", c.db, "--artifact", "voice-1",
		"--name", "note.mp3", "--path", other, "--reason", "key reuse",
		"--idempotency-key", "imp-1"); code == 0 {
		t.Fatalf("key reuse with different content accepted: %s", c.stdout.String())
	}
	if !strings.Contains(c.stderr.String(), "idempotency key already used") {
		t.Fatalf("key conflict stderr: %s", c.stderr.String())
	}

	// Oversize, excluded type, escaping name, symlink: all refused.
	big := filepath.Join(c.dir, "big.bin")
	if err := os.WriteFile(big, make([]byte, files.MaxTransferBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(c.dir, "run.sh")
	if err := os.WriteFile(script, []byte("echo hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(c.dir, "link.mp3")
	if err := os.Symlink(note, link); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"file-import", "--db", c.db, "--artifact", "big-1", "--path", big,
			"--reason", "oversize", "--idempotency-key", "imp-big"},
		{"file-import", "--db", c.db, "--artifact", "bad-1", "--path", script,
			"--reason", "script", "--idempotency-key", "imp-sh"},
		{"file-import", "--db", c.db, "--artifact", "bad-2", "--name", "../escape.mp3",
			"--path", note, "--reason", "traversal", "--idempotency-key", "imp-esc"},
		{"file-import", "--db", c.db, "--artifact", "bad-3", "--path", link,
			"--reason", "symlink", "--idempotency-key", "imp-link"},
		{"file-import", "--db", c.db, "--artifact", "bad-4", "--path", note,
			"--idempotency-key", "imp-noreason"},
	} {
		if code := c.run(args...); code == 0 {
			t.Errorf("%v accepted, want refusal (stdout=%s)", args, c.stdout.String())
		}
	}
	out = c.mustRun("file-list", "--db", c.db)
	for _, id := range []string{"big-1", "bad-1", "bad-2", "bad-3", "bad-4"} {
		if strings.Contains(out, id) {
			t.Fatalf("refused import %s in registry: %s", id, out)
		}
	}
}

// Gap 2 (PR #72 review): the credential/excluded name rules ran
// only on the display name (--name), so a local credential file
// imported under an innocent display name slipped through. The
// real source basename must pass the same rules.
func TestFileImportRefusesCredentialSourceName(t *testing.T) {
	c := newCLI(t)
	for i, srcName := range []string{
		".env", ".env.local", "id_rsa", "id_ed25519.bak",
		"credentials", "credentials.txt", ".netrc",
		"server.key", "run.sh", "my-secret-notes.txt",
		// PR #79 review bypasses: .env extension, prefix before
		// credentials, space copy separator.
		"prod.env", ".git-credentials", "backup-credentials.txt",
		"id_rsa copy", ".env copy", "credentials (1).txt",
	} {
		src := filepath.Join(c.dir, srcName)
		if err := os.WriteFile(src, []byte("synthetic, not a real secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		code := c.run("file-import", "--db", c.db,
			"--artifact", "cred-src-"+string(rune('a'+i)),
			"--name", "note.mp3", "--path", src,
			"--reason", "rename bypass attempt",
			"--idempotency-key", "imp-cred-"+string(rune('a'+i)))
		if code == 0 {
			t.Errorf("source %q imported under display name note.mp3, want refusal", srcName)
		}
	}
	out := c.mustRun("file-list", "--db", c.db)
	if strings.Contains(out, "cred-src-") {
		t.Fatalf("credential-source import in registry: %s", out)
	}
	// A public key is not secret material and stays importable
	// under its own name.
	pub := filepath.Join(c.dir, "id_rsa.pub")
	if err := os.WriteFile(pub, []byte("ssh-rsa AAAAsynthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = c.mustRun("file-import", "--db", c.db, "--artifact", "pub-1",
		"--path", pub, "--reason", "public key",
		"--idempotency-key", "imp-pub")
	if !strings.Contains(out, "imported canonical") {
		t.Fatalf("public key import output: %s", out)
	}
}

// Gap 1 (PR #72 review): symlink refusal was Lstat-then-Open on
// the path, so swapping the path for a symlink between the two
// calls was followed. The open itself must refuse symlinks
// (O_NOFOLLOW) and the regular-file check must run on the opened
// handle (fstat), so there is no check/use gap on the path.
func TestOpenImportSourceRefusesSymlinkAndNonRegular(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "note.mp3")
	if err := os.WriteFile(real, []byte("synthetic audio bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.mp3")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if f, err := openImportSource(link); err == nil {
		f.Close()
		t.Fatal("openImportSource followed a symlink, want refusal at open")
	}
	// A directory is not a regular file on the opened handle.
	if f, err := openImportSource(dir); err == nil {
		f.Close()
		t.Fatal("openImportSource accepted a directory, want refusal")
	}
	// The real file opens and fstat on the handle says regular.
	f, err := openImportSource(real)
	if err != nil {
		t.Fatalf("openImportSource(real): %v", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("handle stat: %v mode=%v", err, info.Mode())
	}
}

// A symlink with an innocent name pointing at a credential
// file is refused twice over: the resolved source basename
// fails the name rules and the open itself refuses links.
func TestFileImportRefusesSymlinkToCredentialFile(t *testing.T) {
	c := newCLI(t)
	cred := filepath.Join(c.dir, ".env")
	if err := os.WriteFile(cred, []byte("synthetic, not a real secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(c.dir, "note.mp3")
	if err := os.Symlink(cred, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if code := c.run("file-import", "--db", c.db, "--artifact", "cred-link",
		"--path", link, "--reason", "link bypass attempt",
		"--idempotency-key", "imp-cred-link"); code == 0 {
		t.Fatalf("symlink to .env imported: %s", c.stdout.String())
	}
	out := c.mustRun("file-list", "--db", c.db)
	if strings.Contains(out, "cred-link") {
		t.Fatalf("refused import in registry: %s", out)
	}
}

// PR #79 review: the resolved-path check looked at the base
// name only, so link -> ~/.ssh followed by link/config (an
// innocent base name inside a credential directory) imported.
// Every segment of the resolved path must pass the credential
// directory rule.
func TestFileImportRefusesResolvedCredentialDirectory(t *testing.T) {
	c := newCLI(t)
	for i, dirName := range []string{".ssh", ".aws", ".gnupg", ".git"} {
		credDir := filepath.Join(c.dir, dirName)
		if err := os.Mkdir(credDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(credDir, "config"),
			[]byte("synthetic, not a real secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(c.dir, "link-"+string(rune('a'+i)))
		if err := os.Symlink(credDir, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		code := c.run("file-import", "--db", c.db,
			"--artifact", "cred-dir-"+string(rune('a'+i)),
			"--name", "note.mp3",
			"--path", filepath.Join(link, "config"),
			"--reason", "credential directory bypass attempt",
			"--idempotency-key", "imp-cred-dir-"+string(rune('a'+i)))
		if code == 0 {
			t.Errorf("%s/config imported through a directory link, want refusal", dirName)
		}
	}
	out := c.mustRun("file-list", "--db", c.db)
	if strings.Contains(out, "cred-dir-") {
		t.Fatalf("credential-directory import in registry: %s", out)
	}
}

// PR #79 review: a parent directory swapped between resolving
// the path and opening it redirected the import. The opened
// handle must be the same file the resolved path stat saw
// (os.SameFile), and the path re-resolved after the open must
// still pass the segment rules. The hook swaps the parent
// deterministically at exactly that point.
func TestOpenCheckedImportSourceRefusesParentSwap(t *testing.T) {
	for _, target := range []string{"other", ".ssh"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			parent := filepath.Join(dir, "data")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(parent, "config"),
				[]byte("benign bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			swapDir := filepath.Join(dir, target)
			if err := os.Mkdir(swapDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(swapDir, "config"),
				[]byte("swapped-in bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Control: without the swap the source opens.
			f, err := openValidatedImportSource(filepath.Join(parent, "config"))
			if err != nil {
				t.Fatalf("openValidatedImportSource(benign): %v", err)
			}
			f.Close()

			var hookErr error
			swap := func() {
				if hookErr = os.Rename(parent, parent+".bak"); hookErr != nil {
					return
				}
				hookErr = os.Symlink(swapDir, parent)
			}
			f, err = openCheckedImportSource(filepath.Join(parent, "config"), swap)
			if hookErr != nil {
				t.Skipf("parent swap unavailable: %v", hookErr)
			}
			if err == nil {
				f.Close()
				t.Fatalf("parent swapped to %s between resolve and open, import accepted", target)
			}
		})
	}
}

// Windows-defensive source names are refused before any
// filesystem access: a colon names an alternate data stream
// and Windows strips a trailing space or dot, so these would
// open as the credential file they shadow. (The files need
// not exist: the name check runs first, which also keeps the
// test valid on Windows, where such names cannot be created.)
func TestOpenValidatedImportSourceRefusesWindowsShadowNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"id_rsa ", "id_rsa.", ".env ", ".env.", "note.txt:stream",
	} {
		f, err := openValidatedImportSource(filepath.Join(dir, name))
		if err == nil {
			f.Close()
			t.Errorf("source name %q accepted, want refusal", name)
		}
	}
}
