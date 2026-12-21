package optemp

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// SignalGrace is how long WithSignals lets the operation unwind after
// SIGINT or SIGTERM before it closes the workspace itself and exits.
var SignalGrace = 10 * time.Second

// exit is a seam for tests.
var exit = os.Exit

// WithSignals returns a context that SIGINT and SIGTERM cancel. The caller
// still closes the workspace on its normal path after the context ends: its
// children, started with exec.CommandContext, are killed and waited for. If
// the operation has not called stop within SignalGrace after the signal,
// WithSignals closes the workspace (removing it, or keeping it in debug mode)
// with context.Canceled and exits with status 128+signal.
//
// stop releases the signal handler; call it after Close.
func WithSignals(ctx context.Context, ws *Workspace) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			signal.Stop(signals)
			close(done)
			cancel()
		})
	}
	go func() {
		var received os.Signal
		select {
		case <-done:
			return
		case received = <-signals:
		}
		cancel()
		timer := time.NewTimer(SignalGrace)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}
		_, _ = ws.Close(context.Canceled)
		status := 130
		if sig, ok := received.(syscall.Signal); ok {
			status = 128 + int(sig)
		}
		exit(status)
	}()
	return ctx, stop
}
