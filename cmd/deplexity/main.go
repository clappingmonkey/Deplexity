// Package main is the entrypoint for the deplexity CLI tool.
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
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alecthomas/kong"

	"github.com/clappingmonkey/deplexity/internal/api"
	"github.com/clappingmonkey/deplexity/internal/auth"
	"github.com/clappingmonkey/deplexity/internal/client"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
	"github.com/schollz/progressbar/v3"
)

// Stamped at build time via -ldflags.
var (
	version   = "dev"
	buildTime = "unknown"
)

var (
	errIncompleteThreadExport = errors.New("thread export incomplete")
	errIncompleteSections     = errors.New("space or skill export incomplete")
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

// CLI defines the top-level command structure.
type CLI struct {
	Verbose bool       `short:"v" help:"Enable verbose/debug output."`
	Login   LoginCmd   `cmd:"" help:"Authenticate with Perplexity (opens browser or accepts --cookie)."`
	Export  ExportCmd  `cmd:"" help:"Export threads, spaces, and profile data."`
	Status  StatusCmd  `cmd:"" help:"Show current session status."`
	Logout  LogoutCmd  `cmd:"" help:"Remove saved session data."`
	Version VersionCmd `cmd:"" help:"Print version information."`
}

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

// ExportCmd handles data export.
type ExportCmd struct {
	Output     string        `short:"o" default:"deplexity-export" help:"Output directory."`
	Format     []string      `short:"f" default:"json,markdown" help:"Export formats (json, markdown, pdf)." enum:"json,markdown,pdf"`
	Threads    bool          `help:"Export threads." default:"true" negatable:""`
	Spaces     bool          `help:"Export spaces/collections." default:"true" negatable:""`
	Profile    bool          `help:"Export user profile." default:"true" negatable:""`
	Delay      int           `help:"Delay between API requests in milliseconds." default:"500"`
	Refresh    bool          `help:"Re-fetch the thread list and updated thread details." default:"false"`
	PDFWorkers int           `help:"Number of parallel workers for PDF generation (0 = auto-detect CPU count)." default:"0" name:"pdf-workers"`
	PDFTimeout time.Duration `help:"Maximum time to render one PDF (0 disables)." default:"30m" name:"pdf-timeout"`
	ForcePDF   bool          `help:"Re-render every PDF, even if its content and the PDF layout are unchanged (up-to-date PDFs are skipped by default)." default:"false" name:"force-pdf"`

	verbose bool // set by main before Run
}

// Help implements kong.HelpProvider with details shown by "export --help".
func (cmd *ExportCmd) Help() string {
	return `PDF export is incremental. A thread's PDF is re-rendered only when the content it shows (title, date, questions, answers, models, source titles and domains) or the PDF layout or renderer version changed. The fingerprint of each rendered PDF is stored next to it in threads/<thread>/.thread.pdf.fingerprint.

Use --force-pdf to re-render every PDF. --refresh re-fetches thread data but does not by itself re-render unchanged PDFs.`
}

func (cmd *ExportCmd) Run(ctx context.Context) error {
	startTime := time.Now()
	delay, err := requestDelay(cmd.Delay)
	if err != nil {
		return err
	}
	if cmd.PDFTimeout < 0 {
		return fmt.Errorf("--pdf-timeout must be non-negative")
	}

	session, err := auth.LoadSession()
	if err != nil {
		return err
	}

	c, err := client.New(session)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDelay(delay)
	c.SetVerbose(cmd.verbose)

	jsonExp := &export.JSONExporter{OutputDir: cmd.Output}

	fmt.Printf("Exporting to: %s\n", cmd.Output)
	fmt.Printf("Formats: %v\n\n", cmd.Format)

	warning, err := export.PrepareOutputDir(cmd.Output)
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}

	// Validate the session before any network phase. A half-valid session lets
	// the list endpoint return an empty result with no error, which would
	// otherwise be cached as a complete, empty index and suppress later runs.
	// Failing here surfaces the "run 'deplexity login'" message immediately.
	if _, err := api.ValidateSession(ctx, c); err != nil {
		return err
	}

	// === Phase 1: Thread index (list all UUIDs) ===
	var threadRefs []models.ThreadRef
	if cmd.Threads {
		listThreads := func(ctx context.Context, onProgress func(int)) ([]models.Thread, error) {
			return api.ListThreads(ctx, c, onProgress)
		}
		threadRefs, err = cmd.fetchThreadIndex(ctx, jsonExp, listThreads)
		if err != nil {
			return err
		}
	}

	// === Phase 2: Fetch thread details (resumable) ===
	var threads []models.Thread
	var threadFailures []models.ThreadExportFailure
	if cmd.Threads && len(threadRefs) > 0 {
		getThread := func(ctx context.Context, uuid string, resume *models.Thread, onPage func(*models.Thread) error) (*models.Thread, error) {
			return api.GetThread(ctx, c, uuid, resume, onPage)
		}
		threads, threadFailures, err = cmd.fetchThreadDetails(ctx, jsonExp, threadRefs, getThread)
		if persistErr := persistThreadRetryState(jsonExp, threadRefs); persistErr != nil {
			if err != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not save thread retry state: %v\n", persistErr)
			} else {
				return persistErr
			}
		}
		if err != nil {
			return err
		}
	}

	// Non-fatal failures of spaces and skills are collected here, written to
	// the manifest, and make the command exit non-zero after everything else
	// has been exported.
	issues := &api.Issues{}

	// === Spaces ===
	var spaces []models.Space
	spaceMembershipKnown := false
	if cmd.Spaces {
		fmt.Print("Fetching spaces...")
		spaces, err = api.ListCollections(ctx, c, issues)
		if err != nil {
			// Cancellation or a rejected session must abort the whole
			// export, not be recorded as a skipped section.
			if api.IsFatal(err) {
				return err
			}
			fmt.Fprintln(os.Stderr, " skipped")
			issues.Add(models.SectionSpaces, "", err)
			spaces = nil
		} else {
			fmt.Printf(" %d spaces found\n", len(spaces))

			// Attach thread UUIDs to spaces from the thread index.
			if len(threadRefs) > 0 {
				spaceThreads := make(map[string][]string)
				for _, ref := range threadRefs {
					if ref.SpaceUUID != "" {
						spaceThreads[ref.SpaceUUID] = append(spaceThreads[ref.SpaceUUID], ref.UUID)
					}
				}
				for i := range spaces {
					spaces[i].ThreadUUIDs = spaceThreads[spaces[i].UUID]
				}
				// A legacy ref without space_known has an unknown, not an
				// empty, space; pruning would treat it as absent.
				spaceMembershipKnown = !slices.ContainsFunc(threadRefs, func(ref models.ThreadRef) bool { return !ref.SpaceKnown })
			}
		}
	}

	// === Profile ===
	var user *models.User
	if cmd.Profile {
		fmt.Print("Fetching profile...")
		user, err = api.GetUser(ctx, c)
		if err != nil {
			return err
		}
		fmt.Printf(" %s\n", user.Email)
	}

	// === Account (global skills) ===
	// Global skills are account-wide and apply to every request regardless of
	// space, so they are fetched once here rather than attached per space.
	// They are skill configuration like space skills, so --no-spaces suppresses
	// them too, keeping that flag's "skip skill fetching" intent intact.
	var account *models.Account
	if cmd.Spaces {
		fmt.Print("Fetching global skills...")
		account, err = api.GetAccount(ctx, c, issues)
		if err != nil {
			// Fatal errors abort; other errors are a skipped section,
			// matching how spaces are handled above.
			if api.IsFatal(err) {
				return err
			}
			fmt.Fprintln(os.Stderr, " skipped")
			issues.Add(models.SectionGlobalSkills, "", err)
			account = nil
		} else {
			fmt.Printf(" %d global skills found\n", len(account.GlobalSkills))
		}
	}

	// === Phase 3: Format export ===
	for _, format := range cmd.Format {
		// A canceled run must not go on to the next format, and must never
		// reach the manifest, which would mark the export as finished.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := cmd.exportFormat(ctx, format, threads, spaces, user, account); err != nil {
			err = fmt.Errorf("export %s failed: %w", format, err)
			if ctx.Err() != nil {
				return err
			}
			// Replace any manifest of an earlier run, which would still
			// describe a finished export.
			sections := append(issues.List(), models.SectionFailure{Section: models.SectionFormat, Item: format, Error: err.Error()})
			manifest := buildManifest(cmd.Format, threads, threadRefs, spaces, account, threadFailures, sections)
			return errors.Join(err, finalizeExport(ctx, jsonExp, manifest))
		}
	}

	// Space membership is only known when both the full thread listing and
	// the space list came back; otherwise a copy could look stale wrongly.
	if spaceMembershipKnown {
		removed, err := export.PruneSpaceThreads(ctx, cmd.Output, spaces, threadRefs, threads)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "Warning: could not remove stale space copies: %v\n", err)
		} else if removed > 0 {
			fmt.Printf("Removed %d stale thread copies from space folders\n", removed)
		}
	}

	// Write the manifest before reporting a partial failure so successful
	// output remains usable and the incomplete run is machine-detectable.
	manifest := buildManifest(cmd.Format, threads, threadRefs, spaces, account, threadFailures, issues.List())

	if err := finalizeExport(ctx, jsonExp, manifest); err != nil {
		return err
	}

	fmt.Printf("\nExport complete: %s (%s)\n", cmd.Output, time.Since(startTime).Round(time.Second))
	return nil
}

func requestDelay(milliseconds int) (time.Duration, error) {
	if milliseconds < 0 {
		return 0, errors.New("--delay must be non-negative")
	}
	maxMilliseconds := int64((time.Duration(1<<63 - 1)) / time.Millisecond)
	if int64(milliseconds) > maxMilliseconds {
		return 0, errors.New("--delay is too large")
	}
	return time.Duration(milliseconds) * time.Millisecond, nil
}

func finalizeExport(ctx context.Context, jsonExp *export.JSONExporter, manifest *models.ExportManifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := jsonExp.ExportManifest(ctx, manifest); err != nil {
		return err
	}
	// A run canceled while the manifest was written does not report success.
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	if len(manifest.FailedThreads) > 0 {
		errs = append(errs, fmt.Errorf("%w: %d of %d threads failed; re-run the same command to resume", errIncompleteThreadExport, len(manifest.FailedThreads), manifest.ExpectedThreads))
	}
	if len(manifest.FailedSections) > 0 {
		errs = append(errs, fmt.Errorf("%w: %d space or skill items failed; see failed_sections in manifest.json", errIncompleteSections, len(manifest.FailedSections)))
	}
	return errors.Join(errs...)
}

func buildManifest(formats []string, threads []models.Thread, refs []models.ThreadRef, spaces []models.Space, account *models.Account, failures []models.ThreadExportFailure, sections []models.SectionFailure) *models.ExportManifest {
	manifest := &models.ExportManifest{
		Version:          version,
		ExportedAt:       time.Now().UTC(),
		Formats:          formats,
		ThreadsComplete:  len(failures) == 0,
		ExpectedThreads:  len(refs),
		FailedThreads:    failures,
		SectionsComplete: len(sections) == 0,
		FailedSections:   sections,
		Counts: models.ExportCounts{
			Threads: len(threads),
			Spaces:  len(spaces),
		},
		ThreadIndex: make(map[string]string),
	}
	for _, ref := range refs {
		manifest.ThreadIndex[ref.UUID] = ref.Slug
	}
	if account != nil {
		manifest.Counts.GlobalSkills = len(account.GlobalSkills)
	}
	for _, t := range threads {
		if manifest.ThreadIndex[t.UUID] == "" {
			manifest.ThreadIndex[t.UUID] = t.Slug
		}
		if t.Bookmarked {
			manifest.Counts.Bookmarks++
		}
		for _, e := range t.Entries {
			manifest.Counts.Sources += len(e.Sources)
		}
	}
	return manifest
}

func persistThreadRetryState(jsonExp *export.JSONExporter, refs []models.ThreadRef) error {
	index, err := jsonExp.LoadThreadIndex()
	if err != nil {
		return fmt.Errorf("could not load thread index to save retry state: %w", err)
	}
	if index == nil {
		return errors.New("could not save thread retry state: thread index is missing")
	}

	byUUID := make(map[string]models.ThreadRef, len(refs))
	for _, ref := range refs {
		byUUID[ref.UUID] = ref
	}
	for i := range index.Threads {
		if ref, ok := byUUID[index.Threads[i].UUID]; ok {
			index.Threads[i].RetryRequired = ref.RetryRequired
			index.Threads[i].FetchedUpdatedAt = ref.FetchedUpdatedAt
			index.Threads[i].CacheSlug = ref.CacheSlug
		}
	}
	if err := jsonExp.SaveThreadIndex(index); err != nil {
		return fmt.Errorf("could not save thread retry state: %w", err)
	}
	return nil
}

type listThreadsFunc func(context.Context, func(int)) ([]models.Thread, error)

// fetchThreadIndex loads a complete cache or safely re-lists from the beginning.
func (cmd *ExportCmd) fetchThreadIndex(ctx context.Context, jsonExp *export.JSONExporter, listThreads listThreadsFunc) ([]models.ThreadRef, error) {
	// Check cache
	if !cmd.Refresh {
		index, err := jsonExp.LoadThreadIndex()
		if err != nil {
			return nil, err
		}
		if indexServableFromCache(index) {
			fmt.Printf("Using cached thread list (%d threads, fetched %s ago)\n", index.Total, time.Since(index.FetchedAt).Round(time.Minute))
			return index.Threads, nil
		}
		if index != nil && !index.Complete && index.Total > 0 {
			fmt.Printf("Cached thread list is incomplete (%d found); re-listing from the start because thread order may have changed\n", index.Total)
		}
	}

	return cmd.freshListThreads(ctx, jsonExp, listThreads)
}

// freshListThreads fetches all threads from scratch and saves partial progress.
func (cmd *ExportCmd) freshListThreads(ctx context.Context, jsonExp *export.JSONExporter, listThreads listThreadsFunc) ([]models.ThreadRef, error) {
	fmt.Print("Fetching thread list...")

	index := &models.ThreadIndex{Complete: false}
	previous, err := jsonExp.LoadThreadIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n  Warning: could not read cached thread list: %v\n", err)
		previous = nil
	}

	threads, err := listThreads(ctx, func(n int) {
		fmt.Printf("\rFetching thread list... %d", n)
	})

	// Always save progress (even on error/interrupt)
	refs := buildRefsFromThreads(threads)
	if previous != nil {
		attachPreviousUpdatedAt(refs, previous.Threads)
	}
	if cmd.Refresh {
		markChangedThreads(refs)
	}
	if err != nil {
		index.Threads = mergeIncompleteThreadRefs(refs, previous)
		index.Total = len(index.Threads)
		_ = jsonExp.SaveThreadIndex(index)
		return nil, err
	}
	index.Threads = refs
	index.Total = len(refs)

	fmt.Printf("\rFetching thread list... %d threads found\n", len(threads))

	if err := finalizeIndex(jsonExp, index); err != nil {
		return nil, err
	}

	return refs, nil
}

// mergeIncompleteThreadRefs keeps the current scan prefix first and retains
// unseen prior refs only as metadata checkpoints. Incomplete indexes are never
// served as complete data; the next run always re-lists from offset zero.
func mergeIncompleteThreadRefs(refs []models.ThreadRef, previous *models.ThreadIndex) []models.ThreadRef {
	if previous == nil {
		return refs
	}

	merged := make([]models.ThreadRef, 0, len(refs)+len(previous.Threads))
	merged = append(merged, refs...)
	seen := make(map[string]bool, len(merged))
	for _, ref := range merged {
		seen[ref.UUID] = true
	}
	for _, ref := range previous.Threads {
		if !seen[ref.UUID] {
			merged = append(merged, ref)
			seen[ref.UUID] = true
		}
	}
	return merged
}

// indexServableFromCache reports whether a cached thread index can be reused
// without re-listing. A complete index with zero threads is rejected even
// though it is marked complete: it is either genuinely empty (cheap to re-list)
// or a bogus empty index cached by an earlier half-valid session, and serving
// it would keep an affected user broken for up to 24h. Requiring Total > 0
// heals such poisoned caches on the next run without needing --refresh.
func indexServableFromCache(index *models.ThreadIndex) bool {
	return index != nil && index.Complete && index.Total > 0 &&
		time.Since(index.FetchedAt) < 24*time.Hour
}

// finalizeIndex persists a fully-listed thread index, marking it complete only
// when it actually contains threads. A half-valid session can make the list
// endpoint return an empty result with no error; marking that complete would
// cache a bogus empty index and suppress later runs for 24h (see fetchThreadIndex).
// Leaving an empty result incomplete forces the next run to re-list.
func finalizeIndex(jsonExp *export.JSONExporter, index *models.ThreadIndex) error {
	index.FetchedAt = time.Now().UTC()
	index.Complete = index.Total > 0
	return jsonExp.SaveThreadIndex(index)
}

func buildRefsFromThreads(threads []models.Thread) []models.ThreadRef {
	refs := make([]models.ThreadRef, 0, len(threads))
	for _, t := range threads {
		refs = append(refs, models.ThreadRef{UUID: t.UUID, Slug: t.Slug, Title: t.Title, SpaceUUID: t.SpaceUUID, SpaceKnown: true, UpdatedAt: t.UpdatedAt})
	}
	return refs
}

type getThreadFunc func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error)

// fetchThreadDetails fetches full details for incomplete or changed threads.
func (cmd *ExportCmd) fetchThreadDetails(ctx context.Context, jsonExp *export.JSONExporter, refs []models.ThreadRef, getThread getThreadFunc) ([]models.Thread, []models.ThreadExportFailure, error) {
	// Determine which threads need fetching
	var missing []int
	failuresByUUID := make(map[string]models.ThreadExportFailure)
	for i, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		cached, err := jsonExp.LoadCompleteThread(ref)
		if needsThreadFetch(cmd.Refresh, ref, cached, err) {
			missing = append(missing, i)
			refs[i].RetryRequired = true
		}
	}

	if len(missing) > 0 {
		fmt.Printf("Fetching thread details: %d/%d remaining\n", len(missing), len(refs))
		bar := progressbar.NewOptions(len(missing),
			progressbar.OptionSetDescription("Fetching details"),
			progressbar.OptionShowCount(),
			progressbar.OptionSetWidth(40),
		)

		for _, refIndex := range missing {
			ref := &refs[refIndex]
			select {
			case <-ctx.Done():
				fmt.Printf("\nInterrupted. Progress saved — resume by running the same command.\n")
				return nil, orderedThreadFailures(refs, failuresByUUID), ctx.Err()
			default:
			}

			partial, err := jsonExp.LoadThread(*ref)
			if err != nil {
				partial = nil
			}
			applyThreadRefMetadata(partial, *ref)
			resume := resumePoint(cmd.Refresh, partial, *ref)
			if resume != nil {
				fmt.Printf("\n  Resuming thread %s (%d entries so far)\n", ref.UUID, len(resume.Entries))
			}

			onPage := func(t *models.Thread) error {
				applyThreadRefMetadata(t, *ref)
				t.ListedUpdatedAt = ref.UpdatedAt
				if err := jsonExp.ExportThread(t); err != nil {
					return &checkpointError{err}
				}
				if err := moveThreadCache(jsonExp, ref, t.Slug); err != nil {
					return &checkpointError{err}
				}
				return nil
			}

			full, err := getThread(ctx, ref.UUID, resume, onPage)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, orderedThreadFailures(refs, failuresByUUID), err
				}
				fmt.Fprintf(os.Stderr, "\n  Warning: could not fetch thread %s: %v\n", ref.UUID, err)
				failuresByUUID[ref.UUID] = models.ThreadExportFailure{UUID: ref.UUID, Title: ref.Title, Stage: fetchFailureStage(err), Error: err.Error()}
				_ = bar.Add(1)
				continue
			}
			applyThreadRefMetadata(full, *ref)
			full.ListedUpdatedAt = ref.UpdatedAt

			// Write to disk immediately
			if err := jsonExp.ExportThread(full); err != nil {
				fmt.Fprintf(os.Stderr, "\n  Warning: could not write thread %s: %v\n", ref.UUID, err)
				failuresByUUID[ref.UUID] = models.ThreadExportFailure{UUID: ref.UUID, Title: ref.Title, Stage: models.ThreadExportStageWrite, Error: err.Error()}
			} else if err := moveThreadCache(jsonExp, ref, full.Slug); err != nil {
				failuresByUUID[ref.UUID] = models.ThreadExportFailure{UUID: ref.UUID, Title: ref.Title, Stage: models.ThreadExportStageWrite, Error: err.Error()}
			} else {
				ref.RetryRequired = false
				ref.FetchedUpdatedAt = ref.UpdatedAt
			}
			_ = bar.Add(1)
		}
		fmt.Println()
	} else {
		fmt.Printf("All %d threads already fetched, skipping detail fetch\n", len(refs))
	}

	// Load all threads from disk
	threads := make([]models.Thread, 0, len(refs))
	for i, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, orderedThreadFailures(refs, failuresByUUID), err
		}
		if _, failed := failuresByUUID[ref.UUID]; failed {
			continue
		}
		t, err := jsonExp.LoadCompleteThread(ref)
		if err != nil {
			failuresByUUID[ref.UUID] = models.ThreadExportFailure{UUID: ref.UUID, Title: ref.Title, Stage: models.ThreadExportStageLoad, Error: err.Error()}
			refs[i].RetryRequired = true
			continue
		}
		changed := applyThreadRefMetadata(t, ref)
		if changed || !jsonExp.HasCanonicalThread(ref) {
			if err := jsonExp.ExportThread(t); err != nil {
				failuresByUUID[ref.UUID] = models.ThreadExportFailure{UUID: ref.UUID, Title: ref.Title, Stage: models.ThreadExportStageWrite, Error: err.Error()}
				refs[i].RetryRequired = true
				continue
			}
		}
		if err := moveThreadCache(jsonExp, &refs[i], t.Slug); err != nil {
			failuresByUUID[ref.UUID] = models.ThreadExportFailure{UUID: ref.UUID, Title: ref.Title, Stage: models.ThreadExportStageWrite, Error: err.Error()}
			refs[i].RetryRequired = true
			continue
		}
		threads = append(threads, *t)
	}

	return threads, orderedThreadFailures(refs, failuresByUUID), nil
}

// applyThreadRefMetadata restores list-only slug and space identity while using
// list title/timestamps only when detail metadata is absent. Empty legacy refs
// retain whatever the detail cache already contains.
func applyThreadRefMetadata(thread *models.Thread, ref models.ThreadRef) bool {
	if thread == nil {
		return false
	}
	changed := false
	if ref.Slug != "" && thread.Slug != ref.Slug {
		thread.Slug = ref.Slug
		changed = true
	}
	if ref.Title != "" && thread.Title == "" {
		thread.Title = ref.Title
		changed = true
	}
	// A current listing is authoritative, including for a thread that was
	// removed from its space; an older ref without SpaceKnown is not.
	if (ref.SpaceKnown || ref.SpaceUUID != "") && thread.SpaceUUID != ref.SpaceUUID {
		thread.SpaceUUID = ref.SpaceUUID
		changed = true
	}
	if !ref.UpdatedAt.IsZero() && thread.UpdatedAt.IsZero() {
		thread.UpdatedAt = ref.UpdatedAt
		changed = true
	}
	return changed
}

func orderedThreadFailures(refs []models.ThreadRef, failuresByUUID map[string]models.ThreadExportFailure) []models.ThreadExportFailure {
	failures := make([]models.ThreadExportFailure, 0, len(failuresByUUID))
	for _, ref := range refs {
		if failure, ok := failuresByUUID[ref.UUID]; ok {
			failures = append(failures, failure)
		}
	}
	return failures
}

// resumePoint reports the checkpoint an interrupted fetch should continue
// from, or nil to fetch from the first page. Refresh runs never resume, since
// entries cached before the thread changed may be stale. Nor does a
// checkpoint written for a different (or unknown) listing timestamp: its
// entries may predate the version of the thread the listing now shows.
func resumePoint(refresh bool, partial *models.Thread, ref models.ThreadRef) *models.Thread {
	if refresh || partial == nil || partial.Complete || partial.NextCursor == "" {
		return nil
	}
	if ref.UpdatedAt.IsZero() || !partial.ListedUpdatedAt.Equal(ref.UpdatedAt) {
		return nil
	}
	return partial
}

func needsThreadFetch(refresh bool, ref models.ThreadRef, cached *models.Thread, err error) bool {
	if ref.RetryRequired || err != nil || cached == nil {
		return true
	}
	return refresh && changedSinceFetch(ref)
}

// changedSinceFetch reports whether the listing shows a thread newer than the
// detail last fetched for it, or gives no way to tell.
func changedSinceFetch(ref models.ThreadRef) bool {
	return ref.UpdatedAt.IsZero() || ref.FetchedUpdatedAt.IsZero() || ref.UpdatedAt.After(ref.FetchedUpdatedAt)
}

// markChangedThreads flags every ref that a --refresh must fetch again, so
// the flag is saved with the index before any detail is fetched. A run that
// stops early then still refetches those threads next time.
func markChangedThreads(refs []models.ThreadRef) {
	for i := range refs {
		if changedSinceFetch(refs[i]) {
			refs[i].RetryRequired = true
		}
	}
}

// attachPreviousUpdatedAt carries the per-thread state of the previous index
// over to freshly listed refs: retry flags, the cached detail's watermark and
// the slug it was written under. The new listing's own UpdatedAt must not
// replace the watermark, or an interrupted --refresh would make the next run
// treat a stale detail as current.
func attachPreviousUpdatedAt(refs []models.ThreadRef, previous []models.ThreadRef) {
	previousByUUID := make(map[string]models.ThreadRef, len(previous))
	for _, ref := range previous {
		previousByUUID[ref.UUID] = ref
	}
	for i := range refs {
		previousRef, ok := previousByUUID[refs[i].UUID]
		if !ok {
			continue
		}
		refs[i].PreviousUpdatedAt = previousRef.UpdatedAt
		refs[i].RetryRequired = previousRef.RetryRequired
		// Older indexes are migrated by LoadThreadIndex. A missing watermark
		// stays missing: the listing's UpdatedAt says nothing about the
		// detail on disk.
		refs[i].FetchedUpdatedAt = previousRef.FetchedUpdatedAt
		refs[i].CacheSlug = previousRef.CacheSlug
		refs[i].PreviousSlug = previousRef.Slug
	}
}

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

// VersionCmd prints version info.
type VersionCmd struct{}

func (cmd *VersionCmd) Run(_ context.Context) error {
	fmt.Printf("deplexity %s (built %s)\n", version, buildTime)
	return nil
}

// interruptContext cancels the returned context on the first SIGINT/SIGTERM
// and force-quits on the second, even if the current operation ignores ctx.
// It keeps listening after the first signal rather than restoring the
// default handling, because a process started with a signal ignored (e.g.
// under nohup or some test runners) would otherwise drop the second one.
func interruptContext(parent context.Context, w io.Writer) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	in := newInterrupter(cancel, forceQuit)
	signal.Notify(in.sigCh, os.Interrupt, syscall.SIGTERM)
	go handleInterrupts(in.sigCh, in.done, cancel, w, in.force)
	return ctx, in.stop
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
func handleInterrupts(sigCh <-chan os.Signal, done <-chan struct{}, cancel context.CancelFunc, w io.Writer, force func(os.Signal)) {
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
			cancel()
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
	kctx.FatalIfErrorf(err)
}

// moveThreadCache records that ref's detail was just written under slug and
// drops the cached copy under the previous cache slug, so a run that stops
// before the index is saved cannot load that older copy instead. An empty
// slug never replaces a known location. The new location is recorded even when
// the old copy cannot be removed, so a retry never goes back to it.
func moveThreadCache(jsonExp *export.JSONExporter, ref *models.ThreadRef, slug string) error {
	if slug == "" {
		return nil
	}
	old := ref.CacheSlug
	ref.CacheSlug = slug
	if old != "" && old != slug {
		if err := jsonExp.DropThreadCache(ref.UUID, old, slug); err != nil {
			return fmt.Errorf("could not drop old cache of thread %s: %w", ref.UUID, err)
		}
	}
	return nil
}

// checkpointError marks a failure to save a fetched page, as opposed to a
// failure to fetch it.
type checkpointError struct{ err error }

func (e *checkpointError) Error() string { return e.err.Error() }
func (e *checkpointError) Unwrap() error { return e.err }

func fetchFailureStage(err error) string {
	if _, ok := errors.AsType[*checkpointError](err); ok {
		return models.ThreadExportStageWrite
	}
	return models.ThreadExportStageFetch
}
