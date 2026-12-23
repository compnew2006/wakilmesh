package maestro

import (
	"path/filepath"
	"testing"
)

// Two serve processes on one DB double-poll the relay and fight
// over the SQLite writer lock (observed in serve.log: two
// "maestro service starting" lines seconds apart). The second
// serve must refuse to start while the first holds the lock.
func TestServeLockExcludesSecondHolder(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "maestro.db")

	first, err := AcquireServeLock(dbPath)
	if err != nil {
		t.Fatalf("first AcquireServeLock: %v", err)
	}
	if _, err := AcquireServeLock(dbPath); err == nil {
		t.Fatal("second AcquireServeLock succeeded while first held the lock")
	}
	if err := first.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	second, err := AcquireServeLock(dbPath)
	if err != nil {
		t.Fatalf("AcquireServeLock after Release: %v", err)
	}
	defer second.Release()
}
