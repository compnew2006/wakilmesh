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
