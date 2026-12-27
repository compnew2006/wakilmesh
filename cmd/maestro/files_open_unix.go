//go:build !windows

package main

import (
	"os"
	"syscall"
)

// openNoFollow opens path refusing a final-component symlink at
// open time (O_NOFOLLOW), so there is no Lstat/Open check-use
// gap a swapped-in symlink can slip through. O_NONBLOCK keeps a
// FIFO or device from hanging the open before the caller's
// fstat regular-file check can refuse it; it does not affect
// reads from a regular file.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
