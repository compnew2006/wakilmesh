//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO must be refused by the handle check, not hang the
// open waiting for a writer.
func TestOpenImportSourceRefusesFifoWithoutHanging(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe.mp3")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		f, err := openImportSource(fifo)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("openImportSource accepted a FIFO, want refusal")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("openImportSource hung opening a FIFO")
	}
}
