package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// lockNotAvailable is the server's 55P03 as the driver reports it.
type lockNotAvailable struct{}

func (lockNotAvailable) Error() string            { return "ERROR #55P03 could not obtain lock" }
func (lockNotAvailable) IntegrityViolation() bool { return false }
func (lockNotAvailable) Field(f byte) string {
	if f == 'C' {
		return sqlStateLockNotAvailable
	}
	return ""
}

// Phase 3 review, S2: which error a start that runs out of time returns
// depends on where the deadline finds it, so each branch is pinned here
// without a database or a clock.
func TestLockRetriesEndOnTheDeadline(t *testing.T) {
	fastRetries(t, func(int) {})

	t.Run("in the backoff", func(t *testing.T) {
		// The deadline passes while the start waits to retry: the start
		// fails with the last lock error. The wait is an hour, so only the
		// deadline can end it.
		first, maxWait := migrationLockRetryFirst, migrationLockRetryMax
		migrationLockRetryFirst, migrationLockRetryMax = time.Hour, time.Hour
		defer func() { migrationLockRetryFirst, migrationLockRetryMax = first, maxWait }()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		err := runWithLockRetries(ctx, func() error {
			attempts++
			cancel()
			return lockNotAvailable{}
		})
		if attempts != 1 || sqlStateOf(err) != sqlStateLockNotAvailable {
			t.Errorf("%d attempts, %v (%q); want 1 and the lock error", attempts, err, sqlStateOf(err))
		}
	})
	t.Run("in an attempt", func(t *testing.T) {
		// The deadline passes inside the next attempt: that attempt's
		// error ends the start as it is, not the lock error before it.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		err := runWithLockRetries(ctx, func() error {
			attempts++
			if attempts == 1 {
				return lockNotAvailable{}
			}
			cancel()
			return ctx.Err()
		})
		if attempts != 2 || !errors.Is(err, context.Canceled) || sqlStateOf(err) != "" {
			t.Errorf("%d attempts, %v (%q); want 2 and the attempt's own error", attempts, err, sqlStateOf(err))
		}
	})
}
