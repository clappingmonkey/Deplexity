package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/clappingmonkey/deplexity/internal/auth"
)

// interruptContext cancels the returned context on the first SIGINT/SIGTERM
// and force-quits on the second, even if the current operation ignores ctx.
// It keeps listening after the first signal rather than restoring the
// default handling, because a process started with a signal ignored (e.g.
// under nohup or some test runners) would otherwise drop the second one.
func interruptContext(parent context.Context, w io.Writer) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	in := newInterrupter(func() { cancel(nil) }, forceQuit)
	signal.Notify(in.sigCh, os.Interrupt, syscall.SIGTERM)
	go handleInterrupts(in.sigCh, in.done, cancelWithSignal(cancel), w, in.force)
	return ctx, in.stop
}

// cancelWithSignal cancels with the signal as the cause, for signalExitCode.
func cancelWithSignal(cancel context.CancelCauseFunc) func(os.Signal) {
	return func(sig os.Signal) { cancel(interruptedError{sig}) }
}

// interruptedError is the cancel cause after the first signal, so main can
// exit with that signal's conventional status.
type interruptedError struct{ sig os.Signal }

func (e interruptedError) Error() string { return "interrupted by " + e.sig.String() }

// signalExitCode is 128+n for the signal that canceled ctx, as a shell
// reports a process killed by it: 130 for SIGINT, 143 for SIGTERM.
func signalExitCode(cause error) int {
	var ie interruptedError
	if errors.As(cause, &ie) {
		if s, ok := ie.sig.(syscall.Signal); ok {
			return 128 + int(s)
		}
	}
	return 130
}

// interrupter owns the shutdown state. stop (normal exit) and force (second
// signal) are mutually exclusive: whichever runs first wins, and the other
// does nothing, so a clean exit can never turn into a forced one or the
// reverse.
type interrupter struct {
	mu       sync.Mutex
	finished bool
	sigCh    chan os.Signal
	done     chan struct{}
	cancel   context.CancelFunc
	quit     func(os.Signal)
}

func newInterrupter(cancel context.CancelFunc, quit func(os.Signal)) *interrupter {
	return &interrupter{
		sigCh:  make(chan os.Signal, 2),
		done:   make(chan struct{}),
		cancel: cancel,
		quit:   quit,
	}
}

// finishLocked stops signal delivery and reports whether this call did it.
func (in *interrupter) finishLocked() bool {
	if in.finished {
		return false
	}
	in.finished = true
	signal.Stop(in.sigCh)
	close(in.done)
	return true
}

func (in *interrupter) stop() {
	in.mu.Lock()
	in.finishLocked()
	in.mu.Unlock()
	in.cancel()
}

// force quits unless stop already ran. The lock is held while quitting so a
// concurrent stop waits for the process to die instead of exiting cleanly.
func (in *interrupter) force(sig os.Signal) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.finishLocked() {
		in.quit(sig)
	}
}

// handleInterrupts cancels on the first signal and calls force on the second.
// It returns when done is closed (normal exit) or after force returns. A
// closed done wins over signals that are already queued.
func handleInterrupts(sigCh <-chan os.Signal, done <-chan struct{}, cancel func(os.Signal), w io.Writer, force func(os.Signal)) {
	for first := true; ; first = false {
		select {
		case sig := <-sigCh:
			if isClosed(done) {
				return
			}
			if !first {
				force(sig)
				return
			}
			cancel(sig)
			// Written asynchronously so a blocked stderr cannot delay the
			// cancellation or a force quit.
			go fmt.Fprintf(w, "\nReceived %v, finishing current operation... (press Ctrl+C or send the signal again to force quit)\n", sig)
		case <-done:
			return
		}
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// forceQuit re-delivers sig with its original handling restored, so the
// process dies from the signal as usual. If that handling is to ignore it,
// it exits with the conventional 128+n status instead.
// forceWarningTimeout bounds the force-quit warning, so a stderr nobody
// reads cannot keep the process alive.
const forceWarningTimeout = 200 * time.Millisecond

// writeBounded writes msg to w, but gives up after wait. A write that blocks
// longer is left behind; the caller is about to exit.
func writeBounded(w io.Writer, msg string, wait time.Duration) {
	done := make(chan struct{})
	go func() {
		_, _ = io.WriteString(w, msg)
		close(done)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func forceQuit(sig os.Signal) {
	// os.Exit skips deferred cleanup, so turn terminal echo back on and stop a
	// login browser first.
	shutdownTerminal()
	if err := auth.KillLoginHelpers(); err != nil {
		writeBounded(os.Stderr, fmt.Sprintf("warning: %v\n", err), forceWarningTimeout)
	}
	code := 130
	if s, ok := sig.(syscall.Signal); ok {
		code = 128 + int(s)
	}
	if p, err := os.FindProcess(os.Getpid()); err == nil && p.Signal(sig) == nil {
		time.Sleep(500 * time.Millisecond)
	}
	os.Exit(code)
}
