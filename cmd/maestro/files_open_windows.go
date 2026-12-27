//go:build windows

package main

import (
	"fmt"
	"os"
)

// openNoFollow is the Windows counterpart of the unix
// O_NOFOLLOW open: Windows has no O_NOFOLLOW, so refuse a
// symlink up front and then prove the opened handle is the
// same file the Lstat saw (os.SameFile). A path swapped for a
// link to a different file between the two calls is caught by
// the identity check; a link swapped in pointing at the very
// same file reads identical content. The maestro's supported
// deployment is unix, where the open itself refuses links.
func openNoFollow(path string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symlink; import the real file path", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("%s changed while opening; import refused", path)
	}
	return f, nil
}
