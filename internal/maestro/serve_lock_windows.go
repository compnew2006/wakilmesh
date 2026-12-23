//go:build windows

package maestro

// ServeLock on Windows: no flock in the standard library, and
// the maestro is deployed on Linux. The guard is a no-op here;
// supervision must prevent duplicate serves instead.
type ServeLock struct{}

func AcquireServeLock(dbPath string) (*ServeLock, error) {
	return &ServeLock{}, nil
}

func (l *ServeLock) Release() error { return nil }
