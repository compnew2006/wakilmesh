package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wakilmesh/internal/files"
)

// ErrImportKeyConflict reports an import idempotency key reused
// with different content (or a different artifact/name): the first
// import stands and the retry is refused visibly, never a silent
// second version under the same key.
var ErrImportKeyConflict = errors.New("store: import idempotency key already used with different content")

// ArtifactImport is the outcome of importing a local file into
// the maestro registry. AlreadyImported is true when the same
// idempotency key and content were imported before: the recorded
// version is returned and nothing new is written.
type ArtifactImport struct {
	ArtifactID      string
	Version         int
	Name            string
	Size            int64
	SHA256          string
	Actor           string
	AlreadyImported bool
}

// ImportArtifact registers data the maestro already holds locally
// (for example a customer voice note the owner handed it) as a new
// canonical artifact version, so file-send can distribute it like
// any member upload. It is the maestro-side counterpart of
// client file-upload: same transfer cap, same excluded types and
// executable-content refusal, same safe-name rules (all enforced
// by files.Split), same registry rows. The import itself is the
// explicit acceptance act — the version lands accepted and
// canonical in one transaction, with actor and reason recorded —
// because there is no member submission to review; distribution
// stays a separate explicit file-send.
//
// Idempotency: the key is recorded with the artifact, name, size,
// and hash it first imported. Repeating the key with identical
// content returns the recorded version (AlreadyImported) and
// writes no second version; repeating it with different content,
// artifact, or name is refused (ErrImportKeyConflict) and the
// refusal is audited. Importing over an existing artifact adds a
// version based on the current canonical and moves the canonical
// pointer; earlier versions stay in history untouched. The name
// is fixed under its id, as with uploads.
func (s *Store) ImportArtifact(artifactID, name, actor, reason, idempotencyKey string, data []byte, now time.Time) (ArtifactImport, error) {
	if actor != "maestro" && actor != "owner" {
		return ArtifactImport{}, fmt.Errorf("store: artifact import actor must be maestro or owner")
	}
	if reason == "" {
		return ArtifactImport{}, fmt.Errorf("store: artifact import needs a recorded reason")
	}
	if idempotencyKey == "" || len(idempotencyKey) > 256 {
		return ArtifactImport{}, fmt.Errorf("store: artifact import needs an idempotency key of at most 256 bytes")
	}
	// Split enforces the section-12 rules before anything is
	// recorded: 2 MiB transfer cap, excluded types, credential
	// names, executable magic, safe relative name, valid id.
	manifest, chunks, err := files.Split(artifactID, name, 0, data)
	if err != nil {
		return ArtifactImport{}, err
	}
	if data == nil {
		// Store empty content as an empty blob, not NULL: NULL is
		// the evidence-purge marker and reads back as purged.
		data = []byte{}
	}
	result := ArtifactImport{
		ArtifactID: artifactID, Name: name,
		Size: manifest.Size, SHA256: manifest.SHA256, Actor: actor,
	}
	err = s.withTxAudited(func(tx *sql.Tx) error {
		var seenArtifact, seenName, seenSHA string
		var seenVersion int
		var seenSize int64
		err := tx.QueryRow(`SELECT artifact_id, version, name, size, sha256
			FROM artifact_imports WHERE idempotency_key = ?`, idempotencyKey).
			Scan(&seenArtifact, &seenVersion, &seenName, &seenSize, &seenSHA)
		switch {
		case err == nil:
			if seenArtifact == artifactID && seenName == name &&
				seenSize == manifest.Size && seenSHA == manifest.SHA256 {
				result.Version = seenVersion
				result.AlreadyImported = true
				_, err := appendAuditTx(tx, actor, "artifact.import_duplicate", artifactID,
					map[string]any{
						"version": seenVersion, "name": name,
						"size": manifest.Size, "sha256": manifest.SHA256,
					}, now)
				return err
			}
			if _, err := appendAuditTx(tx, actor, "artifact.import_refused", artifactID,
				map[string]any{
					"reason": "idempotency_conflict", "name": name,
					"size": manifest.Size, "sha256": manifest.SHA256,
					"recorded_artifact": seenArtifact, "recorded_version": seenVersion,
				}, now); err != nil {
				return err
			}
			return &rejection{err: fmt.Errorf("%w: key first imported %s v%d (%q, %d bytes)",
				ErrImportKeyConflict, seenArtifact, seenVersion, seenName, seenSize)}
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		var existingName string
		var canonical int
		err = tx.QueryRow(`SELECT name, canonical_version FROM artifacts WHERE artifact_id = ?`,
			artifactID).Scan(&existingName, &canonical)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.Exec(`INSERT INTO artifacts
				(artifact_id, name, canonical_version, created_by, created_at, updated_at)
				VALUES (?, ?, 0, ?, ?, ?)`, artifactID, name, actor, nanos(now), nanos(now)); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if existingName != name {
				return fmt.Errorf("%w: artifact %q is %q, import says %q (rename is a new artifact)",
					files.ErrInvalidPayload, artifactID, existingName, name)
			}
		}
		var latest int
		if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM artifact_versions WHERE artifact_id = ?`,
			artifactID).Scan(&latest); err != nil {
			return err
		}
		version := latest + 1
		if _, err := tx.Exec(`INSERT INTO artifact_versions
			(artifact_id, version, base_version, mode, size, sha256, chunk_count, state, conflict,
			 submitted_by, task_id, reference, content, created_at, completed_at,
			 decided_by, decision_reason)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, '', '', ?, ?, ?, ?, ?)`,
			artifactID, version, canonical, string(files.ModeTransfer), manifest.Size,
			manifest.SHA256, len(chunks), ArtifactAccepted, actor, data,
			nanos(now), nanos(now), actor, reason); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE artifacts
			SET canonical_version = ?, updated_at = ? WHERE artifact_id = ?`,
			version, nanos(now), artifactID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO artifact_imports
			(idempotency_key, artifact_id, version, name, size, sha256, actor, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			idempotencyKey, artifactID, version, name, manifest.Size, manifest.SHA256,
			actor, nanos(now)); err != nil {
			return err
		}
		if _, err := appendAuditTx(tx, actor, "artifact.imported", artifactID, map[string]any{
			"version": version, "base_version": canonical, "name": name,
			"size": manifest.Size, "sha256": manifest.SHA256, "reason": reason,
		}, now); err != nil {
			return err
		}
		result.Version = version
		return nil
	})
	if err != nil {
		return ArtifactImport{}, err
	}
	return result, nil
}
