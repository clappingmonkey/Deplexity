package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ErrFileTooLarge reports a download that is larger than the allowed size.
// Nothing past the limit is read.
var ErrFileTooLarge = errors.New("file is larger than the size limit")

// errDownloadStalled cancels a download that received less than
// downloadMinProgress in downloadIdleTimeout.
var errDownloadStalled = errors.New("download stalled")

// A download must receive at least downloadMinProgress bytes in every
// downloadIdleTimeout (about 1 KiB/s), or it is abandoned, so a server that
// trickles a byte now and then cannot hold the export forever. There is no
// limit on the total time.
var (
	downloadIdleTimeout       = 60 * time.Second
	downloadMinProgress int64 = 64 << 10
)

// Download streams an absolute pre-signed URL into w and returns the number of
// bytes written. maxBytes > 0 caps the size: a larger file returns
// ErrFileTooLarge, before anything is written when the server reports the
// size. The caller must discard what was written on any error.
//
// Like GetRawURL it sends no session cookie or API headers, refuses non-https
// URLs and never puts the query string (the signature) in errors or logs. The
// request is retried like GetRawURL until the response starts; a body that
// breaks off is not resumed. Unlike GetRawURL the body has no overall
// timeout, only downloadIdleTimeout between reads.
func (c *Client) Download(ctx context.Context, rawURL string, w io.Writer, maxBytes int64) (int64, error) {
	label, err := checkRawURL(rawURL)
	if err != nil {
		return 0, err
	}

	dctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	resp, err := c.do(dctx, rawURLRequest(label, rawURL, true))
	if err != nil {
		return 0, err
	}
	// Never drain: nothing bounds a drain once the watchdog is stopped, and a
	// stalled body would block forever. Canceling first aborts any read.
	defer func() {
		cancel(nil)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("unexpected response from %s: HTTP %d", label, resp.StatusCode)
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return 0, fmt.Errorf("%w (%d bytes, limit %d)", ErrFileTooLarge, resp.ContentLength, maxBytes)
	}

	watchdog := time.AfterFunc(downloadIdleTimeout, func() { cancel(errDownloadStalled) })
	defer watchdog.Stop()

	var body io.Reader = &idleReader{r: resp.Body, watchdog: watchdog}
	if maxBytes > 0 {
		body = io.LimitReader(body, maxBytes+1)
	}
	n, err := io.Copy(&destWriter{w: w}, body)
	// A canceled read can end in a clean EOF, which for a body without a
	// Content-Length looks like a complete file. dctx is only canceled by the
	// watchdog or the caller before this point, so either way it was cut off.
	if err == nil {
		err = context.Cause(dctx)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return n, ctxErr
		}
		if errors.Is(context.Cause(dctx), errDownloadStalled) {
			return n, fmt.Errorf("download from %s failed: less than %d bytes in %s: %w", label, downloadMinProgress, downloadIdleTimeout, errDownloadStalled)
		}
		var we *writeError
		if errors.As(err, &we) {
			return n, we.err
		}
		return n, fmt.Errorf("download from %s failed: %w", label, redactURLError(err))
	}
	if maxBytes > 0 && n > maxBytes {
		return maxBytes, fmt.Errorf("%w (limit %d bytes)", ErrFileTooLarge, maxBytes)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return n, fmt.Errorf("download from %s ended after %d of %d bytes", label, n, resp.ContentLength)
	}
	c.debugf("downloaded %d bytes from %s", n, label)
	return n, nil
}

// idleReader pushes back the stall watchdog each time another
// downloadMinProgress bytes have arrived.
type idleReader struct {
	r        io.Reader
	watchdog *time.Timer
	progress int64
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.progress += int64(n)
	if r.progress >= downloadMinProgress {
		r.progress = 0
		r.watchdog.Reset(downloadIdleTimeout)
	}
	return n, err
}

// writeError marks a failure of the destination writer, so it is not reported
// as a network failure.
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// destWriter wraps destination write errors in writeError. It hides any
// ReaderFrom on w so the copy goes through idleReader.
type destWriter struct{ w io.Writer }

func (cw *destWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	if err != nil {
		return n, &writeError{err: err}
	}
	return n, nil
}
