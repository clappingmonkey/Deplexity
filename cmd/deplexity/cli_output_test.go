package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

// captureStdout returns what fn printed to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	return <-done
}

func TestThreadListingProgressOnlyRedrawsWithoutVerbose(t *testing.T) {
	list := func(_ context.Context, progress func(int)) ([]models.Thread, error) {
		progress(20)
		progress(40)
		return []models.Thread{{UUID: "a", Slug: "a"}, {UUID: "b", Slug: "b"}}, nil
	}
	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%v", verbose), func(t *testing.T) {
			jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
			cmd := &ExportCmd{verbose: verbose}
			out := captureStdout(t, func() {
				if _, err := cmd.freshListThreads(context.Background(), jsonExp, list); err != nil {
					t.Error(err)
				}
			})
			if got := strings.Contains(out, "\r"); got == verbose {
				t.Errorf("redraws = %v, want %v; output %q", got, !verbose, out)
			}
			if !strings.Contains(out, "2 threads found\n") {
				t.Errorf("output %q lacks the thread count", out)
			}
			if verbose && !strings.HasPrefix(out, "Fetching thread list...\n") {
				t.Errorf("verbose output %q should start on its own line", out)
			}
		})
	}
}

func TestOnlyCanceled(t *testing.T) {
	real := errors.New("disk full")
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, true},
		{"wrapped", fmt.Errorf("export pdf failed: %w", context.Canceled), true},
		{"deadline", fmt.Errorf("pdf timed out: %w", context.DeadlineExceeded), false},
		{"real", real, false},
		{"joined cancels", errors.Join(context.Canceled, fmt.Errorf("x: %w", context.Canceled)), true},
		{"joined with real failure", errors.Join(context.Canceled, real), false},
		{"wrapped join with real failure", fmt.Errorf("finalize: %w", errors.Join(context.Canceled, real)), false},
		{"custom Is that also means deadline", dualError{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := onlyCanceled(tt.err); got != tt.want {
				t.Errorf("onlyCanceled(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestCanceledExit(t *testing.T) {
	canceledBy := func(sig os.Signal) context.Context {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(interruptedError{sig})
		return ctx
	}
	live := context.Background()

	if _, _, ok := canceledExit(live, context.Canceled, "export"); ok {
		t.Error("a cancel the user did not ask for must stay an error")
	}
	if _, _, ok := canceledExit(canceledBy(os.Interrupt), errors.Join(context.Canceled, errors.New("disk full")), "export"); ok {
		t.Error("a real failure must be printed in full")
	}
	msg, code, ok := canceledExit(canceledBy(os.Interrupt), fmt.Errorf("x: %w", context.Canceled), "export")
	if !ok || code != 130 || !strings.HasPrefix(msg, "\nExport canceled.") {
		t.Errorf("SIGINT = (%q, %d, %v), want export message on a new line and 130", msg, code, ok)
	}
	if _, code, _ := canceledExit(canceledBy(syscall.SIGTERM), context.Canceled, "login"); code != 143 {
		t.Errorf("SIGTERM exit = %d, want 143", code)
	}
}

func TestFirstSignalBecomesTheExitCode(t *testing.T) {
	for sig, want := range map[os.Signal]int{os.Interrupt: 130, syscall.SIGTERM: 143} {
		ctx, cancel := context.WithCancelCause(context.Background())
		sigCh := make(chan os.Signal, 1)
		done := make(chan struct{})
		sigCh <- sig
		go func() {
			<-ctx.Done()
			close(done)
		}()
		handleInterrupts(sigCh, done, cancelWithSignal(cancel), io.Discard, func(os.Signal) { t.Error("unexpected force") })
		if got := signalExitCode(context.Cause(ctx)); got != want {
			t.Errorf("%v: exit = %d, want %d", sig, got, want)
		}
	}
}

func TestSectionPromptsOwnLineOnlyWithVerbose(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		cmd := &ExportCmd{verbose: verbose}
		out := captureStdout(t, func() {
			cmd.section("Fetching spaces...")
			cmd.sectionResult(os.Stdout, "7 spaces found")
		})
		want := "Fetching spaces... 7 spaces found\n"
		if verbose {
			want = "Fetching spaces...\n  7 spaces found\n"
		}
		if out != want {
			t.Errorf("verbose=%v: got %q, want %q", verbose, out, want)
		}
	}
}

func TestDetailsProgressBarHiddenWithVerbose(t *testing.T) {
	fetch := func(_ context.Context, uuid string, _ *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		return &models.Thread{UUID: uuid, Slug: uuid, Complete: true}, nil
	}
	for _, verbose := range []bool{false, true} {
		cmd := &ExportCmd{verbose: verbose}
		jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
		refs := []models.ThreadRef{{UUID: "a"}, {UUID: "b"}}
		out := captureStdout(t, func() {
			if _, _, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch); err != nil {
				t.Error(err)
			}
		})
		if hasBar := strings.Contains(out, "Fetching details"); hasBar == verbose {
			t.Errorf("verbose=%v: progress bar shown=%v in %q", verbose, hasBar, out)
		}
		if verbose && strings.Contains(out, "\r") {
			t.Errorf("verbose output redraws: %q", out)
		}
	}
}

// dualError matches both cancellation and a deadline, so it is not a plain
// cancellation and must be printed in full.
type dualError struct{}

func (dualError) Error() string { return "renderer deadline" }

func (dualError) Is(target error) bool {
	return target == context.Canceled || target == context.DeadlineExceeded
}

func TestCanceledMessage(t *testing.T) {
	tests := map[string]string{
		"export":      "Export canceled. Run the same command again to resume from saved progress.",
		"login":       "Login canceled.",
		"status":      "Canceled.",
		"":            "Canceled.",
		"export x":    "Export canceled. Run the same command again to resume from saved progress.",
		dryRunCommand: "Dry run canceled; nothing was written.",
	}
	for command, want := range tests {
		if got := canceledMessage(command); got != want {
			t.Errorf("canceledMessage(%q) = %q, want %q", command, got, want)
		}
	}
}
