// Package main is the entrypoint for the deplexity CLI tool.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/alecthomas/kong"
	"github.com/clappingmonkey/deplexity/internal/auth"
)

// Stamped at build time via -ldflags.
var (
	version   = "dev"
	buildTime = "unknown"
)

// CLI defines the top-level command structure.
type CLI struct {
	Verbose bool       `short:"v" help:"Enable verbose/debug output."`
	Login   LoginCmd   `cmd:"" help:"Authenticate with Perplexity (opens browser or accepts --cookie)."`
	Export  ExportCmd  `cmd:"" help:"Export threads, spaces, and profile data."`
	Status  StatusCmd  `cmd:"" help:"Show current session status."`
	Logout  LogoutCmd  `cmd:"" help:"Remove saved session data."`
	Version VersionCmd `cmd:"" help:"Print version information."`
}

// VersionCmd prints version info.
type VersionCmd struct{}

func (cmd *VersionCmd) Run(_ context.Context) error {
	fmt.Printf("deplexity %s (built %s)\n", version, buildTime)
	return nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == pdfHelperArg {
		if err := runPDFRenderHelper(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == auth.BrowserHelperArg {
		if err := auth.RunBrowserLoginHelper(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	ctx, stop := interruptContext(context.Background(), os.Stderr)
	defer stop()

	var cli CLI
	kctx := kong.Parse(&cli,
		kong.Name("deplexity"),
		kong.Description("Export your Perplexity AI threads, spaces, and profile."),
		kong.UsageOnError(),
		kong.Vars{"version": version},
		kong.BindTo(ctx, (*context.Context)(nil)),
	)

	// Propagate verbose flag to subcommands that need it.
	cli.Export.verbose = cli.Verbose

	err := kctx.Run()
	command := kctx.Command()
	if cli.Export.DryRun {
		command = dryRunCommand
	}
	if msg, code, ok := canceledExit(ctx, err, command); ok {
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(code)
	}
	if err != nil {
		// A progress line may still be open on stdout.
		fmt.Fprintln(os.Stderr)
	}
	kctx.FatalIfErrorf(err)
}

// canceledExit decides whether err is only the user stopping the command. If
// so it returns the message to print instead of err and the exit status. The
// ctx check matters: a cancellation the user did not ask for stays an error.
func canceledExit(ctx context.Context, err error, command string) (string, int, bool) {
	if ctx.Err() == nil || !onlyCanceled(err) {
		return "", 0, false
	}
	// Leading newline: a progress line may still be open on stdout.
	return "\n" + canceledMessage(command), signalExitCode(context.Cause(ctx)), true
}

// onlyCanceled reports whether err is a cancellation and nothing else. A
// joined error that also carries a real failure is not, so that failure is
// still printed in full. The leaf must be context.Canceled itself: an error
// type with a custom Is may match Canceled and also stand for something else.
func onlyCanceled(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		if len(parts) == 0 {
			return false
		}
		for _, part := range parts {
			if !onlyCanceled(part) {
				return false
			}
		}
		return true
	}
	if wrapped := errors.Unwrap(err); wrapped != nil {
		return onlyCanceled(wrapped)
	}
	return err == context.Canceled //nolint:errorlint // identity on purpose, see above
}

// dryRunCommand stands for `export --dry-run` in canceledMessage: it saves
// nothing, so there is no progress to resume.
const dryRunCommand = "export --dry-run"

// canceledMessage is what the CLI prints instead of "context canceled" when
// the user stopped a command.
func canceledMessage(command string) string {
	if command == dryRunCommand {
		return "Dry run canceled; nothing was written."
	}
	switch strings.Fields(command + " x")[0] {
	case "export":
		return "Export canceled. Run the same command again to resume from saved progress."
	case "login":
		return "Login canceled."
	default:
		return "Canceled."
	}
}
