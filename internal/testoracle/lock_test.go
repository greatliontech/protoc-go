package testoracle

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcquireFileLockMutualExclusionAndCancellation(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "nested", ".provision.lock")

	// Already-canceled context must fail immediately without creating/holding the lock.
	canceledCtx, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	if _, err := acquireFileLock(canceledCtx, lockPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled acquireFileLock error = %v, want Canceled", err)
	}

	unlock1, err := acquireFileLock(t.Context(), lockPath)
	if err != nil {
		t.Fatalf("first acquireFileLock failed: %v", err)
	}

	// A concurrent caller with a short deadline must time out while held.
	shortCtx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	if _, err := acquireFileLock(shortCtx, lockPath); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended acquireFileLock error = %v, want DeadlineExceeded", err)
	}

	// Releasing unlock1 allows a waiting contender to acquire cleanly without overlap.
	var active atomic.Int32
	active.Store(1)
	done := make(chan error, 1)
	go func() {
		unlock2, acqErr := acquireFileLock(t.Context(), lockPath)
		if acqErr != nil {
			done <- acqErr
			return
		}
		if prev := active.Add(1); prev != 1 {
			unlock2()
			done <- errors.New("lock overlap detected")
			return
		}
		active.Add(-1)
		unlock2()
		done <- nil
	}()

	time.Sleep(40 * time.Millisecond)
	active.Add(-1)
	unlock1()

	if err := <-done; err != nil {
		t.Fatalf("contender failed: %v", err)
	}
}
