package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

const (
	pdfHelperArg      = "__pdf-render-helper"
	maxPDFRequestSize = 100 * 1024 * 1024
	maxPDFErrorSize   = 64 * 1024
)

var pdfCommand = func(ctx context.Context) (*exec.Cmd, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, executable, pdfHelperArg)
	return cmd, nil
}

type pdfRenderRequest struct {
	Thread models.Thread `json:"thread"`
}

type pdfRenderFunc func(context.Context, *models.Thread) error

func runPDFWorkers(ctx context.Context, threads []models.Thread, workers int, render pdfRenderFunc) error {
	if len(threads) == 0 {
		return ctx.Err()
	}
	if workers <= 0 {
		return fmt.Errorf("PDF worker count must be positive")
	}
	pdfCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var next atomic.Int64
	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if pdfCtx.Err() != nil {
					return
				}
				i := int(next.Add(1) - 1)
				if i >= len(threads) {
					return
				}
				if pdfCtx.Err() != nil {
					return
				}
				if err := render(pdfCtx, &threads[i]); err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}

func renderPDFIsolated(ctx context.Context, timeout time.Duration, thread *models.Thread, targetPath string) error {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return fmt.Errorf("could not create thread directory: %w", err)
	}
	staging, err := export.CreateReplacement(targetPath)
	if err != nil {
		return fmt.Errorf("could not create PDF staging file: %w", err)
	}
	stagingPath := staging.Name()
	defer os.Remove(stagingPath)
	// Closes the file on every early return; the second Close after the
	// explicit one below only returns an ignored error.
	defer staging.Close()

	renderCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		renderCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	request := pdfRenderRequest{Thread: *thread}
	requestJSON, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("could not encode PDF render request: %w", err)
	}
	if len(requestJSON) > maxPDFRequestSize {
		return fmt.Errorf("PDF render request for thread %q (%s) exceeds the %d-byte limit", thread.Title, thread.UUID, maxPDFRequestSize)
	}
	cmd, err := pdfCommand(renderCtx)
	if err != nil {
		return fmt.Errorf("could not locate PDF renderer: %w", err)
	}
	cmd.Stdin = bytes.NewReader(requestJSON)
	cmd.Stdout = staging
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		_ = staging.Close()
		if err := ctx.Err(); err != nil {
			return err
		}
		if timeout > 0 && errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("PDF TIMEOUT: thread %q (%s) exceeded the %s per-thread limit; the renderer was terminated and no new PDF was published; any existing PDF was left unchanged; remaining PDF work was canceled: %w", thread.Title, thread.UUID, timeout, context.DeadlineExceeded)
		}
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return fmt.Errorf("render PDF for thread %q (%s): %s", thread.Title, thread.UUID, message)
		}
		return fmt.Errorf("render PDF for thread %q (%s): %w", thread.Title, thread.UUID, runErr)
	}
	if err := staging.Sync(); err != nil {
		_ = staging.Close()
		return fmt.Errorf("could not flush PDF staging file: %w", err)
	}
	if err := staging.Close(); err != nil {
		return fmt.Errorf("could not close PDF staging file: %w", err)
	}
	info, err := os.Stat(stagingPath)
	if err != nil {
		return fmt.Errorf("PDF renderer did not produce output for thread %q (%s): %w", thread.Title, thread.UUID, err)
	}
	if info.Size() == 0 {
		return fmt.Errorf("PDF renderer produced an empty file for thread %q (%s)", thread.Title, thread.UUID)
	}
	// A run canceled while the PDF was being flushed must not publish it.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(stagingPath, targetPath); err != nil {
		return fmt.Errorf("could not publish PDF for thread %q (%s): %w", thread.Title, thread.UUID, err)
	}
	// Best effort, like writeFileAtomic: persist the rename itself.
	if dir, err := os.Open(filepath.Dir(targetPath)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

type limitedBuffer struct {
	data      []byte
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := maxPDFErrorSize - len(b.data)
	if remaining > 0 {
		if remaining > len(p) {
			remaining = len(p)
		}
		b.data = append(b.data, p[:remaining]...)
	}
	if remaining < len(p) {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	if b.truncated {
		return string(b.data) + "... [truncated]"
	}
	return string(b.data)
}

func runPDFRenderHelper(in io.Reader, out io.Writer) error {
	requestJSON, err := io.ReadAll(io.LimitReader(in, maxPDFRequestSize+1))
	if err != nil {
		return fmt.Errorf("could not read PDF render request: %w", err)
	}
	if len(requestJSON) > maxPDFRequestSize {
		return fmt.Errorf("PDF render request exceeds the %d-byte limit", maxPDFRequestSize)
	}
	var request pdfRenderRequest
	decoder := json.NewDecoder(bytes.NewReader(requestJSON))
	if err := decoder.Decode(&request); err != nil {
		return fmt.Errorf("could not decode PDF render request: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("PDF render request contains trailing JSON")
		}
		return fmt.Errorf("could not validate PDF render request: %w", err)
	}
	data, err := export.GenerateThreadPDF(&request.Thread)
	if err != nil {
		return err
	}
	if _, err := out.Write(data); err != nil {
		return fmt.Errorf("could not write generated PDF: %w", err)
	}
	return nil
}
