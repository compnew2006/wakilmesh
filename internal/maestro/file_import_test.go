package maestro

import (
	"context"
	"testing"

	"wakilmesh/internal/protocol"
)

// Import then distribute: a locally imported artifact is a
// canonical version file-send can queue to a member (manifest +
// chunks), exactly like an accepted member upload. This is the
// voice-note path: the maestro holds the bytes, the free member
// receives them as an artifact for transcription.
func TestImportedArtifactDistributesViaFileSend(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	ctx := context.Background()

	data := []byte("synthetic audio bytes for the distribution test")
	imp, err := f.st.ImportArtifact("voice-note-9", "voice/note.mp3", "maestro",
		"customer voice note for transcription", "import-voice-9", data, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if imp.Version != 1 {
		t.Fatalf("import: %+v", imp)
	}
	// version 0 = canonical, the file-send default.
	if err := f.svc.SendArtifact(ctx, "worker-a", "voice-note-9", 0, "send-voice-9"); err != nil {
		t.Fatal(err)
	}
	pending, err := f.st.PendingFor("worker-a", 100)
	if err != nil {
		t.Fatal(err)
	}
	var manifests, chunks int
	for _, item := range pending {
		switch item.Envelope.Type {
		case protocol.MessageFileManifest:
			manifests++
		case protocol.MessageFileChunk:
			chunks++
		}
	}
	if manifests != 1 || chunks != 1 {
		t.Fatalf("distribution queued manifests=%d chunks=%d, want 1/1", manifests, chunks)
	}
}
