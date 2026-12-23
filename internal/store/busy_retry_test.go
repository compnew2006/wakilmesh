package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// The maestro DB is opened by several processes at once (serve,
// the 5s wake hook, CLI commands). A writer in another process
// must not surface as a failed operation: busy errors retry with
// backoff until the lock clears. Real contention, not a fake
// error string: a second connection holds BEGIN IMMEDIATE.
func TestRetryBusyWaitsOutRealWriterLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "maestro.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(`BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(`INSERT INTO meta(key, value) VALUES('lock-holder', '1')`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		_, _ = other.Exec(`COMMIT`)
	}()

	// busy_timeout inside SQLite is 5s, which alone would wait
	// this out; shrink it on the store connection so the retry
	// loop is what carries the operation through.
	if _, err := st.db.Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	err = retryBusy(10*time.Second, func() error {
		attempts++
		// Raw write, bypassing withTx's own retry, so this
		// loop is what carries the operation through.
		_, err := st.db.Exec(`INSERT INTO meta(key, value) VALUES('busy-test', '1')
			ON CONFLICT(key) DO UPDATE SET value = '1'`)
		return err
	})
	if err != nil {
		t.Fatalf("retryBusy under real lock: %v", err)
	}
	if attempts < 2 {
		t.Fatalf("attempts = %d, want retry after busy", attempts)
	}
}

func TestRetryBusyDoesNotRetryOtherErrors(t *testing.T) {
	attempts := 0
	want := errors.New("no such table: nope")
	err := retryBusy(5*time.Second, func() error {
		attempts++
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (non-busy errors are not retried)", attempts)
	}
}

// A rejection whose audit entry already committed must never
// rerun, even when it wraps a busy error — rerunning would
// duplicate the audit record or contradict the rejection.
func TestRetryBusyNeverRetriesCommittedRejection(t *testing.T) {
	attempts := 0
	want := errors.New("task exists: SQLITE_BUSY")
	err := retryBusy(5*time.Second, func() error {
		attempts++
		return &committedError{want}
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (committed rejection not retried)", attempts)
	}
}

// Busy detection is by typed driver code: user-controlled IDs
// containing "SQLITE_BUSY" in plain error text are not locks.
func TestIsBusyErrorIgnoresPlainText(t *testing.T) {
	for _, msg := range []string{
		"database is locked (5) (SQLITE_BUSY)",
		"task SQLITE_BUSY already exists",
		"constraint failed",
	} {
		if isBusyError(errors.New(msg)) {
			t.Errorf("isBusyError(%q) = true, want false for untyped error", msg)
		}
	}
	if isBusyError(nil) {
		t.Error("isBusyError(nil) = true, want false")
	}
}
