package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// errStuck means that a Bluetooth call never returned. The library can't be used
// after that, only a restart of the process helps.
var errStuck = errors.New("Bluetooth is not responding")

// withDeadline runs f with a context that expires after the timeout. The calls of the
// Bluetooth library can't be cancelled and sometimes never return, so if f is still
// running after a further grace period, it is abandoned and the error is errStuck.
func withDeadline[T any](ctx context.Context, timeout, grace time.Duration, f func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1) // buffered, so that an abandoned f can still finish
	go func() {
		value, err := f(ctx)
		done <- result{value, err}
	}()

	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		// Give f a chance to disconnect properly.
		select {
		case r = <-done:
		case <-time.After(grace):
			r.err = errStuck
		}
	}
	if r.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.err = fmt.Errorf("timed out after %s: %w", timeout, r.err)
	}
	return r.value, r.err
}
