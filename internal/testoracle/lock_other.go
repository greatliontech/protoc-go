//go:build !unix && !windows

package testoracle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// acquireFileLock provides a minimal O_EXCL lockfile fallback for platforms
// without unix.Flock or windows.LockFileEx. Callers should pass a context with
// a deadline because a crashed lock holder leaves the lockfile on disk.
func acquireFileLock(ctx context.Context, lockPath string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			var once sync.Once
			return func() {
				once.Do(func() {
					_ = f.Close()
					_ = os.Remove(lockPath)
				})
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func isTextFileBusy(error) bool {
	return false
}
