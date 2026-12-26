package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"wakilmesh/internal/files"
	"wakilmesh/internal/maestro"
	"wakilmesh/internal/store"
)

// Artifact commands (Task 10): the maestro is the canonical home.
// file-list/file-show read the registry; file-accept moves the
// canonical pointer (accepting a conflict is the explicit
// resolution); file-reject closes a version; file-send distributes
// a version (default canonical) to a member. file-import registers
// a file the maestro already holds locally as a canonical version
// (owner order 2026-12-25), the maestro-side counterpart of
// client file-upload.

func printArtifact(c *cliEnv, art store.Artifact) {
	fmt.Fprintf(c.stdout, "%s %q canonical=v%d created_by=%s\n",
		art.ArtifactID, art.Name, art.CanonicalVersion, art.CreatedBy)
	for _, v := range art.Versions {
		fmt.Fprintf(c.stdout, "  v%d base=v%d %s %s size=%d sha256=%s by=%s",
			v.Version, v.BaseVersion, v.Mode, v.State, v.Size, v.SHA256, v.SubmittedBy)
		if v.Conflict {
			fmt.Fprint(c.stdout, " conflict")
		}
		if v.Reference != "" {
			fmt.Fprintf(c.stdout, " reference=%s", v.Reference)
		}
		if v.DecidedBy != "" {
			fmt.Fprintf(c.stdout, " decided_by=%s reason=%q", v.DecidedBy, v.DecisionReason)
		}
		fmt.Fprintln(c.stdout)
	}
}

func (c *cliEnv) cmdFileList(args []string) error {
	fs := c.flags("file-list")
	dbPath := c.dbFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := c.openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	artifacts, err := st.ListArtifacts()
	if err != nil {
		return err
	}
	if len(artifacts) == 0 {
		fmt.Fprintln(c.stdout, "no artifacts")
		return nil
	}
	for _, art := range artifacts {
		printArtifact(c, art)
	}
	return nil
}

func (c *cliEnv) cmdFileShow(args []string) error {
	fs := c.flags("file-show")
	dbPath := c.dbFlag(fs)
	artifact := fs.String("artifact", "", "artifact id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *artifact == "" {
		return fmt.Errorf("--artifact is required")
	}
	st, err := c.openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	art, found, err := st.GetArtifact(*artifact)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("unknown artifact %q", *artifact)
	}
	printArtifact(c, art)
	return nil
}

func (c *cliEnv) cmdFileDecide(accept bool) func([]string) error {
	return func(args []string) error {
		name := "file-reject"
		if accept {
			name = "file-accept"
		}
		fs := c.flags(name)
		dbPath := c.dbFlag(fs)
		artifact := fs.String("artifact", "", "artifact id")
		version := fs.Int("version", 0, "version to decide")
		actor := fs.String("actor", "maestro", "decider: maestro|owner")
		reason := fs.String("reason", "", "decision reason (recorded)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *artifact == "" || *version <= 0 || *reason == "" {
			return fmt.Errorf("--artifact, --version and --reason are required")
		}
		if *actor != "maestro" && *actor != "owner" {
			return fmt.Errorf("--actor must be maestro or owner")
		}
		st, err := c.openStore(*dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		if accept {
			err = st.AcceptArtifactVersion(*artifact, *version, *actor, *reason, time.Now())
		} else {
			err = st.RejectArtifactVersion(*artifact, *version, *actor, *reason, time.Now())
		}
		if err != nil {
			return err
		}
		art, _, err := st.GetArtifact(*artifact)
		if err != nil {
			return err
		}
		printArtifact(c, art)
		return nil
	}
}

func (c *cliEnv) cmdFileSend(args []string) error {
	fs := c.flags("file-send")
	dbPath := c.dbFlag(fs)
	identityPath := c.identityFlag(fs)
	mailboxURL := c.mailboxFlag(fs)
	to := fs.String("to", "", "recipient member")
	artifact := fs.String("artifact", "", "artifact id")
	version := fs.Int("version", 0, "version to send (0 = canonical)")
	nonce := fs.String("idempotency-key", "", "distribution idempotency nonce (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *to == "" || *artifact == "" || *nonce == "" {
		return fmt.Errorf("--to, --artifact and --idempotency-key are required")
	}
	svc, st, err := c.service(*dbPath, *identityPath, *mailboxURL, maestro.Config{})
	if err != nil {
		return err
	}
	defer st.Close()
	if err := svc.SendArtifact(c.ctx, *to, *artifact, *version, *nonce); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "artifact %s v%d queued for %s\n", *artifact, *version, *to)
	return nil
}

// openImportSource opens the import source refusing symlinks
// at open time and proves regular-file-ness on the opened
// handle (fstat), never on the path: a path swapped between a
// stat and an open cannot redirect the import (PR #72 review).
func openImportSource(path string) (*os.File, error) {
	f, err := openNoFollow(path)
	if err != nil {
		// Message only (the refusal already happened at open):
		// name the symlink plainly instead of a bare ELOOP.
		if info, lerr := os.Lstat(path); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink; import the real file path", path)
		}
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return f, nil
}

// cmdFileImport reads a local file (regular file only, no symlink
// following, transfer cap enforced before and during the read)
// and registers it as a canonical artifact version. Nothing is
// sent to any member: distribution stays an explicit file-send.
func (c *cliEnv) cmdFileImport(args []string) error {
	fs := c.flags("file-import")
	dbPath := c.dbFlag(fs)
	artifact := fs.String("artifact", "", "artifact id")
	name := fs.String("name", "", "artifact name (safe relative path; default: file base name)")
	path := fs.String("path", "", "local file to import")
	actor := fs.String("actor", "maestro", "importer: maestro|owner")
	reason := fs.String("reason", "", "import reason (recorded)")
	nonce := fs.String("idempotency-key", "", "import idempotency key (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *artifact == "" || *path == "" || *reason == "" || *nonce == "" {
		return fmt.Errorf("--artifact, --path, --reason and --idempotency-key are required")
	}
	if *actor != "maestro" && *actor != "owner" {
		return fmt.Errorf("--actor must be maestro or owner")
	}
	// The credential/excluded name rules bind the real source
	// file, not just the display name: importing a local .env
	// or id_rsa under --name note.mp3 is the same material
	// travelling (PR #72 review). Check the basename as given
	// and, when it resolves differently, the resolved target's
	// basename too. Parent directory names are not checked.
	if err := files.ValidateName(filepath.Base(*path)); err != nil {
		return fmt.Errorf("source file name refused: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(*path); err == nil {
		if base := filepath.Base(resolved); base != filepath.Base(*path) {
			if err := files.ValidateName(base); err != nil {
				return fmt.Errorf("source file name refused: %w", err)
			}
		}
	}
	f, err := openImportSource(*path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > files.MaxTransferBytes {
		return fmt.Errorf("%s is %d bytes, over the %d transfer cap; reference mode is for member uploads, an oversize local file moves over the owner's channel",
			*path, info.Size(), files.MaxTransferBytes)
	}
	// Cap the read itself, not just the stat: a file growing
	// between stat and read must not slip past the limit.
	data, err := io.ReadAll(io.LimitReader(f, files.MaxTransferBytes+1))
	if err != nil {
		return err
	}
	if len(data) > files.MaxTransferBytes {
		return fmt.Errorf("%s grew past the %d transfer cap while reading", *path, files.MaxTransferBytes)
	}
	artifactName := *name
	if artifactName == "" {
		artifactName = filepath.Base(*path)
	}
	st, err := c.openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	imp, err := st.ImportArtifact(*artifact, artifactName, *actor, *reason, *nonce, data, time.Now())
	if err != nil {
		return err
	}
	if imp.AlreadyImported {
		fmt.Fprintf(c.stdout, "artifact %s v%d %q already imported (idempotency key seen, no new version) size=%d sha256=%s\n",
			imp.ArtifactID, imp.Version, imp.Name, imp.Size, imp.SHA256)
		return nil
	}
	fmt.Fprintf(c.stdout, "artifact %s v%d %q imported canonical size=%d sha256=%s\n",
		imp.ArtifactID, imp.Version, imp.Name, imp.Size, imp.SHA256)
	return nil
}
