package store

import (
	"errors"
	"time"

	"modernc.org/sqlite"
)

// busyBudget bounds how long a store operation waits out a writer
// in another process (serve, the wake hook, and CLI commands all
// open the same DB file). The serve loop already retries on its
// next cycle, but CLI commands and startup audits have no second
// chance — a transient lock must not fail them. Each attempt
// also waits up to busy_timeout inside SQLite, so the budget is
// checked between attempts, not a hard wall.
const busyBudget = 30 * time.Second

// isBusyError detects SQLITE_BUSY/SQLITE_LOCKED by typed driver
// code, never by message text: IDs are user-controlled and may
// literally contain "SQLITE_BUSY", which must not look like a
// lock (it would stall the store mutex retrying a rejection
// that already committed its audit entry).
func isBusyError(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
			return true
		}
	}
	return false
}

// committedError marks an error whose transaction already
// committed (rejection audit entries): retrying would rerun the
// operation and duplicate the audit record, so retryBusy must
// return it untouched even if it wraps a busy error.
type committedError struct{ err error }

func (e *committedError) Error() string { return e.err.Error() }
func (e *committedError) Unwrap() error { return e.err }

// retryBusy reruns fn while it fails with SQLITE_BUSY, backing
// off 25ms → 500ms, until budget elapses. fn must be safe to
// rerun after a rollback: transaction bodies write only through
// their tx, and any captured accumulator must be reset at the
// top of fn (see AckQueue, ApplyEvidenceRetention,
// ReconcileProject).
func retryBusy(budget time.Duration, fn func() error) error {
	deadline := time.Now().Add(budget)
	delay := 25 * time.Millisecond
	for {
		err := fn()
		if err == nil {
			return nil
		}
		var committed *committedError
		if errors.As(err, &committed) {
			return committed.err
		}
		if !isBusyError(err) {
			return err
		}
		if time.Now().Add(delay).After(deadline) {
			return err
		}
		time.Sleep(delay)
		if delay < 500*time.Millisecond {
			delay *= 2
		}
	}
}
