package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/clappingmonkey/deplexity/internal/auth"
	"github.com/clappingmonkey/deplexity/internal/models"
)

// LoginCmd handles authentication.
type LoginCmd struct {
	Cookie  string `help:"Session token to use instead of browser login. Use '-' to read it from stdin, which keeps it out of the process list and shell history. DEPLEXITY_COOKIE is also read." placeholder:"TOKEN" env:"DEPLEXITY_COOKIE"`
	Browser string `help:"Chrome, Chromium, Edge or Brave executable for browser login (default: auto-detect)." placeholder:"PATH" env:"DEPLEXITY_BROWSER"`

	stdin io.Reader // os.Stdin unless set by tests
}

func (cmd *LoginCmd) Run(ctx context.Context) error {
	var session *models.SavedSession
	var err error

	switch {
	case cmd.Cookie == "-":
		var token string
		if token, err = cmd.readStdinToken(ctx); err != nil {
			return err
		}
		session, err = auth.CookieLogin(ctx, token)
	case cmd.Cookie != "":
		session, err = auth.CookieLogin(ctx, cmd.Cookie)
	default:
		session, err = cmd.browserLogin(ctx)
	}
	if err != nil {
		return err
	}

	if err := auth.SaveSession(session); err != nil {
		return fmt.Errorf("could not save session: %w", err)
	}

	path, _ := auth.SessionPath()
	fmt.Printf("Session saved to: %s\n", path)
	return nil
}

// Replaced by tests.
var (
	browserLoginFunc   = auth.BrowserLogin
	confirmSessionFunc = auth.ConfirmSession
)

// browserLogin captures a session in the browser and confirms Perplexity
// accepts it. A session the server rejects is not saved; if the check itself
// cannot run (e.g. no network), the captured session is kept with a warning.
func (cmd *LoginCmd) browserLogin(ctx context.Context) (*models.SavedSession, error) {
	session, err := browserLoginFunc(ctx, cmd.Browser)
	if err != nil {
		return nil, err
	}
	info, err := confirmSessionFunc(ctx, session)
	switch {
	case errors.Is(err, auth.ErrSessionRejected):
		return nil, err
	case err != nil:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		fmt.Fprintf(os.Stderr, "Warning: %v; saving the session without confirming it.\n", err)
	case info.Email != "":
		fmt.Printf("Logged in as: %s\n", info.Email)
	}
	return session, nil
}

// StatusCmd shows current session info.
type StatusCmd struct{}

func (cmd *StatusCmd) Run(ctx context.Context) error {
	session, err := auth.LoadSession()
	if err != nil {
		return err
	}

	info, err := auth.ValidateSession(ctx, session)
	if err != nil {
		return err
	}

	if !info.Valid {
		fmt.Println("Session: INVALID (expired or revoked)")
		fmt.Println("Run 'deplexity login' to re-authenticate.")
		return nil
	}

	fmt.Printf("Session: VALID\n")
	fmt.Printf("Email:   %s\n", info.Email)
	if !info.ExpiresAt.IsZero() {
		fmt.Printf("Expires: %s\n", info.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"))
	}

	return nil
}

// LogoutCmd removes the session.
type LogoutCmd struct{}

func (cmd *LogoutCmd) Run(_ context.Context) error {
	if !auth.SessionExists() {
		fmt.Println("No session found — already logged out.")
		return nil
	}
	if err := auth.DeleteSession(); err != nil {
		return err
	}
	fmt.Println("Session removed.")
	return nil
}
