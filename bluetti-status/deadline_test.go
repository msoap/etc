package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestWithDeadline(t *testing.T) {
	const timeout, grace = time.Minute, 3 * time.Second
	stuck := func(release <-chan struct{}) func(context.Context) (int, error) {
		return func(context.Context) (int, error) {
			<-release
			return 0, nil
		}
	}

	t.Run("finishes in time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			got, err := withDeadline(t.Context(), timeout, grace, func(context.Context) (int, error) { return 42, nil })
			if got != 42 || err != nil {
				t.Errorf("got %d, %v", got, err)
			}
		})
	})

	t.Run("stops at the deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := withDeadline(t.Context(), timeout, grace, func(ctx context.Context) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			})
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errStuck) {
				t.Errorf("unexpected error: %v", err)
			}
			if d := time.Since(start); d != timeout {
				t.Errorf("took %s", d)
			}
		})
	})

	t.Run("never returns", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			defer close(release)
			start := time.Now()
			_, err := withDeadline(t.Context(), timeout, grace, stuck(release))
			if !errors.Is(err, errStuck) {
				t.Errorf("unexpected error: %v", err)
			}
			if d := time.Since(start); d != timeout+grace {
				t.Errorf("took %s", d)
			}
		})
	})

	t.Run("interrupted while stuck", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			defer close(release)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			start := time.Now()
			_, err := withDeadline(ctx, timeout, grace, stuck(release))
			if !errors.Is(err, errStuck) {
				t.Errorf("unexpected error: %v", err)
			}
			if d := time.Since(start); d != grace {
				t.Errorf("took %s", d)
			}
		})
	})
}

// Running out of the overall time says nothing about whether the station is encrypted.
func TestDeadlineDuringHandshake(t *testing.T) {
	for _, tt := range []struct {
		timeout time.Duration
		want    error
	}{
		{handshakeTimeout / 2, context.DeadlineExceeded},
		{handshakeTimeout * 2, errNoChallenge},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), tt.timeout)
			defer cancel()
			_, err := readRegisters(ctx, newFakeStation(t, false), true, false)
			if !errors.Is(err, tt.want) {
				t.Errorf("timeout %s: got %v, want %v", tt.timeout, err, tt.want)
			}
		})
	}
}
