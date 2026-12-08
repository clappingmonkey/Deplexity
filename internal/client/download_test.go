package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testSignature = "?X-Amz-Signature=secret-signature"

// net/http drains a small redirect body inside Client.Do, before Download
// gets a response to watch; a body that never comes must not hang it.
func TestDownloadDoesNotHangOnRedirectBodies(t *testing.T) {
	old := streamResponseTimeout
	streamResponseTimeout = 200 * time.Millisecond
	t.Cleanup(func() { streamResponseTimeout = old })

	for name, location := range map[string]string{"followed": "/target", "refused": "http://plain.test/target"} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			var requests atomic.Int32
			srv, c := newDownloadServer(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Location", location)
				w.Header().Set("Content-Length", "1000")
				w.WriteHeader(http.StatusFound)
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
			c.retryWait = func(context.Context, time.Duration) error { return nil }

			done := make(chan error, 1)
			go func() {
				_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, io.Discard, 0)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("Download succeeded")
				}
				if strings.Contains(err.Error(), "secret") {
					t.Errorf("error leaks the signature: %v", err)
				}
				// A refused redirect is permanent, also when the deadline
				// fired while its body was drained: no retries.
				var redirect *redirectError
				if name == "refused" && (!errors.As(err, &redirect) || requests.Load() != 1) {
					t.Errorf("refused redirect: err = %v after %d requests, want one request and a redirectError", err, requests.Load())
				}
			case <-time.After(15 * time.Second):
				t.Fatal("Download hung on a redirect body")
			}
		})
	}
}

func newDownloadServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Client) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	hc := srv.Client()
	hc.CheckRedirect = checkRedirect
	return srv, &Client{http: hc, baseURL: srv.URL}
}

func TestDownloadStreamsBodyWithoutSessionHeaders(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 100_000)
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" || r.Header.Get("x-app-apiclient") != "" {
			t.Errorf("download sent session headers: %v", r.Header)
		}
		_, _ = w.Write(payload)
	})
	c.cookies = []*http.Cookie{{Name: "session", Value: "token"}}

	var buf bytes.Buffer
	n, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &buf, 0)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if n != int64(len(payload)) || !bytes.Equal(buf.Bytes(), payload) {
		t.Fatalf("Download wrote %d bytes, want %d", n, len(payload))
	}
}

func TestDownloadRejectsDeclaredOversizeBeforeReading(t *testing.T) {
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1000))
	})
	var buf bytes.Buffer
	_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &buf, 10)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("Download error = %v, want ErrFileTooLarge", err)
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %d bytes of a file declared too large", buf.Len())
	}
}

func TestDownloadRejectsUndeclaredOversize(t *testing.T) {
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, _ *http.Request) {
		for range 10 {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 100))
			w.(http.Flusher).Flush()
		}
	})
	var buf bytes.Buffer
	_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &buf, 250)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("Download error = %v, want ErrFileTooLarge", err)
	}
	if buf.Len() > 251 {
		t.Errorf("read %d bytes past a 250 byte limit", buf.Len())
	}
}

func TestDownloadAbortsStalledBody(t *testing.T) {
	old := downloadIdleTimeout
	downloadIdleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { downloadIdleTimeout = old })

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})

	var buf bytes.Buffer
	_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &buf, 0)
	if !errors.Is(err, errDownloadStalled) {
		t.Fatalf("Download error = %v, want errDownloadStalled", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks the signature: %v", err)
	}
}

// eofOnCancelBody sends a few bytes and then, once the request is canceled,
// ends with a clean EOF, as a transport can when the cancel races with the
// read.
type eofOnCancelBody struct {
	ctx  context.Context
	sent bool
}

func (b *eofOnCancelBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "partial"), nil
	}
	<-b.ctx.Done()
	return 0, io.EOF
}

func (b *eofOnCancelBody) Close() error { return nil }

// A stalled download must fail even when the canceled body reports EOF;
// with no Content-Length nothing else would tell it from a complete file.
func TestDownloadStallIsNotSuccessWhenBodyEndsCleanly(t *testing.T) {
	old := downloadIdleTimeout
	downloadIdleTimeout = 50 * time.Millisecond
	t.Cleanup(func() { downloadIdleTimeout = old })

	c := &Client{http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: -1,
			Header:        http.Header{},
			Body:          &eofOnCancelBody{ctx: r.Context()},
			Request:       r,
		}, nil
	})}}

	var buf bytes.Buffer
	_, err := c.Download(context.Background(), "https://storage.test/file"+testSignature, &buf, 0)
	if !errors.Is(err, errDownloadStalled) {
		t.Fatalf("Download error = %v, want errDownloadStalled", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := c.Download(ctx, "https://storage.test/file"+testSignature, &buf, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Download error = %v, want context.Canceled", err)
	}
}

// A body that keeps trickling a few bytes never gets below the idle timeout
// between reads, but must still be abandoned.
func TestDownloadAbortsTricklingBody(t *testing.T) {
	oldTimeout, oldProgress := downloadIdleTimeout, downloadMinProgress
	downloadIdleTimeout, downloadMinProgress = 200*time.Millisecond, 1024
	t.Cleanup(func() { downloadIdleTimeout, downloadMinProgress = oldTimeout, oldProgress })

	srv, c := newDownloadServer(t, func(w http.ResponseWriter, r *http.Request) {
		for {
			if _, err := w.Write([]byte("x")); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-time.After(20 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
	})

	done := make(chan error, 1)
	go func() {
		_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, io.Discard, 0)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errDownloadStalled) {
			t.Fatalf("Download error = %v, want errDownloadStalled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("trickling download was never abandoned")
	}
}

// A response that is given up on (too large, or retried) must not be
// drained: its body may never arrive, and nothing would end the wait.
func TestDownloadDoesNotWaitForAbandonedBodies(t *testing.T) {
	for name, status := range map[string]int{"too large": http.StatusOK, "retried": http.StatusServiceUnavailable} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			srv, c := newDownloadServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "1000")
				w.WriteHeader(status)
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
			c.retryWait = func(context.Context, time.Duration) error { return nil }

			done := make(chan error, 1)
			go func() {
				_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &bytes.Buffer{}, 10)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("Download succeeded")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Download blocked on a body it gave up on")
			}
		})
	}
}

func TestDownloadRejectsShortBody(t *testing.T) {
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = w.Write([]byte("abc"))
	})
	_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &bytes.Buffer{}, 0)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("Download error = %v, want a short-body error without the signature", err)
	}
}

func TestDownloadReturnsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		cancel()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})

	_, err := c.Download(ctx, srv.URL+"/file"+testSignature, &bytes.Buffer{}, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Download error = %v, want context.Canceled", err)
	}
}

func TestDownloadErrorsHideSignature(t *testing.T) {
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "expired secret-body", http.StatusForbidden)
	})
	_, err := c.Download(context.Background(), srv.URL+"/file"+testSignature, &bytes.Buffer{}, 0)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Download error = %v, want HTTP 403", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks the signature or body: %v", err)
	}
}

func TestDownloadRefusesNonHTTPS(t *testing.T) {
	c := &Client{}
	_, err := c.Download(context.Background(), "http://example.test/file"+testSignature, &bytes.Buffer{}, 0)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("Download error = %v, want a refusal without the signature", err)
	}
}

type failingWriter struct{}

var errDiskFull = errors.New("disk full")

func (failingWriter) Write([]byte) (int, error) { return 0, errDiskFull }

func TestDownloadReportsWriteErrors(t *testing.T) {
	srv, c := newDownloadServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("data"))
	})
	_, err := c.Download(context.Background(), srv.URL+"/file", failingWriter{}, 0)
	if !errors.Is(err, errDiskFull) {
		t.Fatalf("Download error = %v, want the writer's error", err)
	}
}

func TestErrorSnippetHidesURLSecrets(t *testing.T) {
	for in, want := range map[string]string{
		`{"detail":"bad url https://bucket.test/a/b.png?X-Amz-Signature=SECRET"}`: `{"detail":"bad url https://bucket.test/a/b.png[redacted]"}`,
		`{"url":"https:\/\/bucket.test\/x?sig=SECRET#frag"}`:                      `{"url":"https:\/\/bucket.test\/x[redacted]"}`,
		`see https://user:SECRET@host.test/path for details`:                      `see https://host.test/path[redacted] for details`,
		`plain https://host.test/path is fine`:                                    `plain https://host.test/path is fine`,
		`no url here`:                                                             `no url here`,
	} {
		got := readErrorSnippet(strings.NewReader(in))
		if got != want {
			t.Errorf("readErrorSnippet(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPostErrorHidesEchoedSignedURL(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"detail":"invalid https://storage.test/f?X-Amz-Signature=SECRET"}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{http: srv.Client(), baseURL: srv.URL}
	err := c.Post(context.Background(), "/rest/download", map[string]string{"url": "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "422") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("Post error = %v, want HTTP 422 without the signature", err)
	}
}

func TestErrorSnippetDecodesJSONEscapesBeforeRedacting(t *testing.T) {
	for _, body := range []string{
		`{"detail":"https:\/\/storage.test\/f\u003fX-Amz-Signature=SECRET"}`,
		`{"detail":"\u0068ttps://user:SECRET\u0040storage.test/f"}`,
		`{"detail":"https://storage.test/f\u0023SECRET"}`,
	} {
		if got := readErrorSnippet(strings.NewReader(body)); strings.Contains(got, "SECRET") {
			t.Errorf("readErrorSnippet(%s) = %s", body, got)
		}
	}
}
