//go:build unix

package testoracle

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRunRetryingTextFileBusyUnix(t *testing.T) {
	t.Parallel()

	// Succeeds after transient wrapped ETXTBSY errors.
	calls := 0
	err := runRetryingTextFileBusy(t.Context(), func() error {
		calls++
		if calls < 4 {
			return fmt.Errorf("fork/exec /tmp/fake-protoc: %w", unix.ETXTBSY)
		}
		return nil
	})
	if err != nil || calls != 4 {
		t.Fatalf("transient ETXTBSY recovery: calls=%d err=%v, want calls=4 err=nil", calls, err)
	}

	// Stops at attempt == 10 (11 total invocations) when ETXTBSY persists.
	calls = 0
	err = runRetryingTextFileBusy(t.Context(), func() error {
		calls++
		return fmt.Errorf("fork/exec /tmp/fake-protoc: %w", unix.ETXTBSY)
	})
	if !errors.Is(err, unix.ETXTBSY) || calls != 11 {
		t.Fatalf("retry cap: calls=%d err=%v, want calls=11 ETXTBSY", calls, err)
	}

	// Honors context cancellation during backoff.
	ctx, cancel := context.WithCancel(t.Context())
	calls = 0
	err = runRetryingTextFileBusy(ctx, func() error {
		calls++
		cancel()
		return fmt.Errorf("fork/exec /tmp/fake-protoc: %w", unix.ETXTBSY)
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled context: calls=%d err=%v, want calls=1 context.Canceled", calls, err)
	}
}
