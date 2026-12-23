package store

import (
	"strings"
	"time"
)

// busyBudget bounds how long a store operation waits out a writer
// in another process (serve, the wake hook, and CLI commands all
// open the same DB file). The serve loop already retries on its
// next cycle, but CLI commands and startup audits have no second
// chance — a transient lock must not fail them.
const busyBudget = 30 * time.Second

func isBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

// retryBusy reruns fn while it fails with SQLITE_BUSY, backing
// off 25ms → 500ms, until budget elapses. fn must be safe to
// rerun after a rollback: store transaction bodies only write
// through their tx, so a busy failure leaves nothing behind.
func retryBusy(budget time.Duration, fn func() error) error {
	deadline := time.Now().Add(budget)
	delay := 25 * time.Millisecond
	for {
		err := fn()
		if err == nil || !isBusyError(err) {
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
