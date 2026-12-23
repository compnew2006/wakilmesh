package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// The maestro DB is opened by several processes at once (serve,
// the 5s wake hook, CLI commands). A writer in another process
// must not surface as a failed operation: busy errors retry with
// backoff until the lock clears.
func TestRetryBusySucceedsAfterTransientLocks(t *testing.T) {
	attempts := 0
	err := retryBusy(5*time.Second, func() error {
		attempts++
		if attempts < 4 {
			return errors.New("database is locked (5) (SQLITE_BUSY)")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retryBusy: %v", err)
	}
	if attempts != 4 {
		t.Fatalf("attempts = %d, want 4", attempts)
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

func TestRetryBusyGivesUpAfterBudget(t *testing.T) {
	start := time.Now()
	err := retryBusy(300*time.Millisecond, func() error {
		return fmt.Errorf("database is locked (5) (SQLITE_BUSY)")
	})
	if err == nil {
		t.Fatal("expected busy error after budget")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("retryBusy ran %v, budget was 300ms", elapsed)
	}
}

func TestIsBusyError(t *testing.T) {
	for _, msg := range []string{
		"database is locked (5) (SQLITE_BUSY)",
		"database table is locked",
		"SQLITE_BUSY: database is locked",
	} {
		if !isBusyError(errors.New(msg)) {
			t.Errorf("isBusyError(%q) = false, want true", msg)
		}
	}
	if isBusyError(errors.New("constraint failed")) {
		t.Error("isBusyError(constraint) = true, want false")
	}
	if isBusyError(nil) {
		t.Error("isBusyError(nil) = true, want false")
	}
}
