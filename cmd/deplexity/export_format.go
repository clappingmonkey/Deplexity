package main

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

func (cmd *ExportCmd) exportFormat(ctx context.Context, format string, threads []models.Thread, spaces []models.Space, user *models.User, account *models.Account) error {
	total := len(threads)

	switch format {
	case "json":
		exp := &export.JSONExporter{OutputDir: cmd.Output}
		// Thread JSONs are already written during Phase 2; just write the rich index.
		if len(threads) > 0 {
			if err := exp.ExportThreadIndex(threads); err != nil {
				return err
			}
			fmt.Printf("  JSON: %d threads indexed\n", total)
		}
		if len(spaces) > 0 {
			if err := exp.ExportSpaces(ctx, spaces, threads); err != nil {
				return err
			}
		}
		if user != nil {
			if err := exp.ExportUser(user); err != nil {
				return err
			}
		}
		if account != nil {
			if err := exp.ExportAccount(account); err != nil {
				return err
			}
		}

	case "markdown":
		exp := &export.MarkdownExporter{OutputDir: cmd.Output}
		for i := range threads {
			select {
			case <-ctx.Done():
				fmt.Printf("\n  Cancelling...\n")
				return ctx.Err()
			default:
			}
			if cmd.verbose {
				fmt.Printf("  Markdown: [%d/%d] %s\n", i+1, total, threads[i].Title)
			} else {
				fmt.Printf("\r  Markdown: %d/%d threads", i+1, total)
			}
			if err := exp.ExportThread(&threads[i]); err != nil {
				return err
			}
		}
		if total > 0 {
			fmt.Println()
		}
		if len(spaces) > 0 {
			if err := exp.ExportSpaces(ctx, spaces, threads); err != nil {
				return err
			}
		}
		if user != nil {
			if err := exp.ExportUser(user); err != nil {
				return err
			}
		}
		if account != nil {
			if err := exp.ExportAccount(account); err != nil {
				return err
			}
		}

	case "pdf":
		exp := export.NewPDFExporter(cmd.Output)
		defer exp.Close()

		if total > 0 {
			// Skip threads whose PDF was already rendered from identical inputs.
			pending := make([]models.Thread, 0, total)
			for i := range threads {
				if err := ctx.Err(); err != nil {
					fmt.Printf("  Cancelling...\n")
					return err
				}
				if !cmd.ForcePDF {
					fingerprint, err := export.ThreadPDFFingerprint(&threads[i])
					if err != nil {
						return err
					}
					if exp.PDFUpToDate(&threads[i], fingerprint) {
						if cmd.verbose {
							fmt.Printf("  PDF: up to date, skipping %s\n", threads[i].Title)
						}
						continue
					}
				}
				pending = append(pending, threads[i])
			}
			if err := ctx.Err(); err != nil {
				fmt.Printf("  Cancelling...\n")
				return err
			}
			upToDate := total - len(pending)

			if len(pending) == 0 {
				fmt.Printf("  PDF: all %d threads up to date (use --force-pdf to re-render)\n", total)
			} else {
				// Determine worker count.
				workers := cmd.PDFWorkers
				maxWorkers := runtime.NumCPU()
				if workers <= 0 {
					workers = maxWorkers
				}
				if workers > maxWorkers {
					workers = maxWorkers
				}
				if workers > len(pending) {
					workers = len(pending)
				}

				var rendered atomic.Int64
				progress := func() string {
					return fmt.Sprintf("\r  PDF: %d/%d rendered, %d up to date (%d workers)", rendered.Load(), len(pending), upToDate, workers)
				}

				// Progress printer (100ms ticker, normal mode only).
				progressDone := make(chan struct{})
				var progressWG sync.WaitGroup
				if !cmd.verbose {
					progressWG.Go(func() {
						ticker := time.NewTicker(100 * time.Millisecond)
						defer ticker.Stop()
						for {
							select {
							case <-ticker.C:
								fmt.Print(progress())
							case <-progressDone:
								return
							}
						}
					})
				}

				err := runPDFWorkers(ctx, pending, workers, func(ctx context.Context, thread *models.Thread) error {
					if cmd.verbose {
						fmt.Printf("  PDF: [%d/%d] %s\n", rendered.Load()+1, len(pending), thread.Title)
					}
					fingerprint, err := export.ThreadPDFFingerprint(thread)
					if err != nil {
						return err
					}
					// Drop the old fingerprint first and record the new one only
					// after the PDF is published, so an interrupted or failed
					// render is always retried on the next run.
					if err := exp.RemovePDFFingerprint(thread); err != nil {
						return err
					}
					if err := renderPDFIsolated(ctx, cmd.PDFTimeout, thread, exp.ThreadPDFPath(thread)); err != nil {
						return err
					}
					if err := exp.WritePDFFingerprint(thread, fingerprint); err != nil {
						return err
					}
					rendered.Add(1)
					return nil
				})
				close(progressDone)
				progressWG.Wait()

				// Final progress line.
				fmt.Println(progress())
				if ctx.Err() != nil {
					fmt.Printf("  Cancelling...\n")
					return ctx.Err()
				}

				if err != nil {
					return err
				}
			}
		}

		if len(spaces) > 0 {
			if err := exp.ExportSpaces(ctx, spaces, threads); err != nil {
				return err
			}
		}
	}

	return nil
}
