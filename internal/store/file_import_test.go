package store

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"wakilmesh/internal/files"
)

// Maestro local import (owner order 2026-12-25): a file the
// maestro already holds becomes a canonical artifact version in
// one audited act, under the same section-12 rules as a member
// upload, with an idempotency key that makes retries safe and
// key reuse with different content a visible refusal.
func TestImportArtifactCanonicalAndIdempotent(t *testing.T) {
	st, _ := openTemp(t)
	data := []byte("synthetic voice-note bytes, not a real recording")

	imp, err := st.ImportArtifact("voice-note-1", "voice/note.mp3", "maestro",
		"owner handed the maestro a customer voice note for transcription",
		"import-voice-1", data, t0)
	if err != nil {
		t.Fatal(err)
	}
	if imp.Version != 1 || imp.AlreadyImported || imp.Size != int64(len(data)) ||
		imp.SHA256 != files.HashBytes(data) {
		t.Fatalf("import outcome: %+v", imp)
	}
	// Canonical immediately: file-send's version 0 resolves it.
	version, content, err := st.CanonicalArtifact("voice-note-1")
	if err != nil || version.Version != 1 || version.State != ArtifactAccepted ||
		version.SubmittedBy != "maestro" || version.DecidedBy != "maestro" ||
		!bytes.Equal(content, data) {
		t.Fatalf("canonical after import: %+v %q err=%v", version, content, err)
	}
	art, found, err := st.GetArtifact("voice-note-1")
	if err != nil || !found || art.CanonicalVersion != 1 || art.CreatedBy != "maestro" ||
		art.Name != "voice/note.mp3" || len(art.Versions) != 1 {
		t.Fatalf("registry after import: %+v found=%v err=%v", art, found, err)
	}

	// Same key, same content: no second version.
	again, err := st.ImportArtifact("voice-note-1", "voice/note.mp3", "maestro",
		"retry after a crash", "import-voice-1", data, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !again.AlreadyImported || again.Version != 1 {
		t.Fatalf("idempotent retry: %+v", again)
	}
	art, _, _ = st.GetArtifact("voice-note-1")
	if len(art.Versions) != 1 {
		t.Fatalf("retry wrote a second version: %+v", art.Versions)
	}

	// Same key, different content: visible refusal, audited,
	// registry untouched.
	if _, err := st.ImportArtifact("voice-note-1", "voice/note.mp3", "maestro",
		"different bytes under a used key", "import-voice-1",
		[]byte("other bytes"), t0); !errors.Is(err, ErrImportKeyConflict) {
		t.Fatalf("key reuse with different content: %v", err)
	}
	// Same key, different artifact: also a conflict.
	if _, err := st.ImportArtifact("voice-note-2", "voice/note.mp3", "maestro",
		"same key other artifact", "import-voice-1", data, t0); !errors.Is(err, ErrImportKeyConflict) {
		t.Fatalf("key reuse for another artifact: %v", err)
	}
	art, _, _ = st.GetArtifact("voice-note-1")
	if len(art.Versions) != 1 || art.CanonicalVersion != 1 {
		t.Fatalf("conflict touched the registry: %+v", art)
	}
	if _, found, _ := st.GetArtifact("voice-note-2"); found {
		t.Fatal("conflicting import created its artifact")
	}

	audit, err := st.AuditForSubject("voice-note-1")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range audit {
		kinds[e.Kind]++
		if strings.Contains(e.Detail, "synthetic voice-note") {
			t.Fatalf("audit detail carries file content: %s", e.Detail)
		}
	}
	if kinds["artifact.imported"] != 1 || kinds["artifact.import_duplicate"] != 1 ||
		kinds["artifact.import_refused"] != 1 {
		t.Fatalf("audit kinds: %v", kinds)
	}

	// A second import under a new key is a new version based on
	// the canonical, which moves; v1 stays in history.
	data2 := []byte("second synthetic take")
	imp2, err := st.ImportArtifact("voice-note-1", "voice/note.mp3", "owner",
		"corrected take from the owner", "import-voice-2", data2, t0)
	if err != nil {
		t.Fatal(err)
	}
	if imp2.Version != 2 || imp2.AlreadyImported {
		t.Fatalf("second import: %+v", imp2)
	}
	version, content, err = st.CanonicalArtifact("voice-note-1")
	if err != nil || version.Version != 2 || version.BaseVersion != 1 ||
		!bytes.Equal(content, data2) {
		t.Fatalf("canonical after second import: %+v %q err=%v", version, content, err)
	}
	art, _, _ = st.GetArtifact("voice-note-1")
	if len(art.Versions) != 2 || art.Versions[0].SHA256 != files.HashBytes(data) {
		t.Fatalf("history after second import: %+v", art.Versions)
	}
	// The name is fixed under its id, as with uploads.
	if _, err := st.ImportArtifact("voice-note-1", "voice/renamed.mp3", "maestro",
		"rename attempt", "import-voice-3", data, t0); err == nil {
		t.Fatal("import renamed an existing artifact")
	}
}

func TestImportArtifactRefusals(t *testing.T) {
	st, _ := openTemp(t)
	cases := []struct {
		name       string
		artifactID string
		artName    string
		actor      string
		reason     string
		key        string
		data       []byte
	}{
		{"oversize", "big-1", "big.bin", "maestro", "too big", "k-big",
			bytes.Repeat([]byte("x"), files.MaxTransferBytes+1)},
		{"excluded extension", "bad-1", "run.sh", "maestro", "script", "k-sh",
			[]byte("echo hi")},
		{"credential name", "bad-2", ".env", "maestro", "creds", "k-env",
			[]byte("TOKEN=x")},
		{"executable magic under innocent name", "bad-3", "note.mp3", "maestro", "mz", "k-mz",
			[]byte{'M', 'Z', 0x90, 0x00}},
		{"escaping name", "bad-4", "../escape.mp3", "maestro", "traversal", "k-esc",
			[]byte("bytes")},
		{"absolute name", "bad-5", "/etc/passwd", "maestro", "absolute", "k-abs",
			[]byte("bytes")},
		{"bad artifact id", "../bad", "note.mp3", "maestro", "id", "k-id",
			[]byte("bytes")},
		{"unknown actor", "bad-6", "note.mp3", "worker-a", "actor", "k-actor",
			[]byte("bytes")},
		{"missing reason", "bad-7", "note.mp3", "maestro", "", "k-reason",
			[]byte("bytes")},
		{"missing key", "bad-8", "note.mp3", "maestro", "key", "",
			[]byte("bytes")},
	}
	for _, tc := range cases {
		if _, err := st.ImportArtifact(tc.artifactID, tc.artName, tc.actor,
			tc.reason, tc.key, tc.data, t0); err == nil {
			t.Errorf("%s: import accepted, want refusal", tc.name)
		}
		if _, found, _ := st.GetArtifact(tc.artifactID); found {
			t.Errorf("%s: refused import left a registry entry", tc.name)
		}
	}
	// A refused import does not burn its key: the corrected retry
	// under the same key succeeds.
	if _, err := st.ImportArtifact("bad-1", "run.txt", "maestro",
		"corrected name", "k-sh", []byte("echo hi"), t0); err != nil {
		t.Fatalf("corrected retry under a refused key: %v", err)
	}
	// Empty file imports as an empty canonical version, like an
	// empty upload.
	imp, err := st.ImportArtifact("empty-1", "empty.txt", "maestro",
		"empty placeholder", "k-empty", nil, t0)
	if err != nil {
		t.Fatal(err)
	}
	if imp.Size != 0 || imp.SHA256 != files.HashBytes(nil) {
		t.Fatalf("empty import: %+v", imp)
	}
	if _, content, err := st.CanonicalArtifact("empty-1"); err != nil || len(content) != 0 {
		t.Fatalf("empty canonical: %q err=%v", content, err)
	}
}
