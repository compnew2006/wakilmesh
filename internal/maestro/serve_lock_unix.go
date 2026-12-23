//go:build !windows

package maestro

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ServeLock is the single-instance guard for `maestro serve`.
// Two serve processes on one DB double-poll the relay, double-
// forward mail, and fight over the SQLite writer lock — the
// serve log shows pairs of "maestro service starting" seconds
// apart from exactly that. The lock is an flock on a file next
// to the DB; the kernel releases it when the holder dies, so a
// crashed serve never blocks its supervised replacement.
type ServeLock struct {
	file *os.File
}

func AcquireServeLock(dbPath string) (*ServeLock, error) {
	if dbPath == ":memory:" {
		return &ServeLock{}, nil
	}
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("maestro: --db is required")
	}
	// Fresh installs: store.Open creates the directory, but
	// the lock is taken before it — create it here too.
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("maestro: serve lock directory: %w", err)
	}
	path := dbPath + ".serve.lock"
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("maestro: serve lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("maestro: another serve process already holds %s; refusing to start a second one", path)
		}
		return nil, fmt.Errorf("maestro: serve lock %s: %w", path, err)
	}
	// Record the holder for operators; best effort.
	_ = file.Truncate(0)
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	return &ServeLock{file: file}, nil
}

func (l *ServeLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	err := l.file.Close()
	l.file = nil
	return err
}
