package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/clappingmonkey/deplexity/internal/api"
	"github.com/clappingmonkey/deplexity/internal/auth"
	"github.com/clappingmonkey/deplexity/internal/client"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

var (
	errIncompleteThreadExport = errors.New("thread export incomplete")
	errIncompleteSections     = errors.New("export incomplete")
)

// ExportCmd handles data export.
type ExportCmd struct {
	Output  string   `short:"o" default:"deplexity-export" help:"Output directory."`
	Format  []string `short:"f" default:"json,markdown" help:"Export formats (json, markdown, pdf)." enum:"json,markdown,pdf"`
	Threads bool     `help:"Export threads." default:"true" negatable:""`
	Spaces  bool     `help:"Export spaces/collections." default:"true" negatable:""`
	Profile bool     `help:"Export user profile." default:"true" negatable:""`
	Delay   int      `help:"Delay between API requests in milliseconds." default:"500"`
	Refresh bool     `help:"Re-fetch the thread list and updated thread details." default:"false"`
	// RefreshFiles exists because the API gives no hash or modification
	// time: a file changed upstream without changing size looks up to date.
	RefreshFiles bool          `name:"refresh-files" help:"Download project files and artifacts again even when a file of the same size is already saved." default:"false" env:"DEPLEXITY_REFRESH_FILES"`
	PDFWorkers   int           `help:"Number of parallel workers for PDF generation (0 = auto-detect CPU count)." default:"0" name:"pdf-workers"`
	PDFTimeout   time.Duration `help:"Maximum time to render one PDF (0 disables)." default:"30m" name:"pdf-timeout"`
	ForcePDF     bool          `help:"Re-render every PDF, even if its content and the PDF layout are unchanged (up-to-date PDFs are skipped by default)." default:"false" name:"force-pdf"`

	Files        bool     `help:"Download project files and artifacts (--no-files skips both)." default:"true" negatable:"" env:"DEPLEXITY_FILES"`
	ProjectFiles bool     `help:"Download files uploaded to spaces (needs --spaces)." default:"true" negatable:"" name:"project-files" env:"DEPLEXITY_PROJECT_FILES"`
	Artifacts    bool     `help:"Download generated artifacts (images, documents, apps, charts, ...)." default:"true" negatable:"" env:"DEPLEXITY_ARTIFACTS"`
	MaxFileSize  byteSize `help:"Skip project files and artifacts larger than this, e.g. 500MB or 2GiB (default: ${default}; 0 = no limit)." default:"1GiB" name:"max-file-size" placeholder:"SIZE" env:"DEPLEXITY_MAX_FILE_SIZE"`

	DryRun bool `short:"n" name:"dry-run" help:"Show what would be fetched, downloaded and rendered, with known sizes, and write nothing."`

	verbose bool // set by main before Run
}

// Help implements kong.HelpProvider with details shown by "export --help".
func (cmd *ExportCmd) Help() string {
	return `PDF export is incremental. A thread's PDF is re-rendered only when the content it shows (title, date, questions, answers, models, source titles and domains) or the PDF layout or renderer version changed. The fingerprint of each rendered PDF is stored next to it in threads/<thread>/.thread.pdf.fingerprint.

Use --force-pdf to re-render every PDF. --refresh re-fetches thread data but does not by itself re-render unchanged PDFs.

Files uploaded to spaces are saved under spaces/<space>/files/ with their original folders and names. Generated artifacts (images, documents, apps, charts, ...) are saved under artifacts/<type>/ and listed in artifacts/index.json and in each thread's Markdown. These downloads can make an export much bigger; use --no-files, --no-project-files, --no-artifacts or --max-file-size to limit them. Files already on disk with the same size are not downloaded again. Files over --max-file-size are listed under skipped_files in manifest.json.

Use --dry-run (-n) to see what the same command would fetch, download and render, with known sizes. It only lists, and writes nothing.`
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
	if cmd.MaxFileSize < 0 {
		return fmt.Errorf("--max-file-size must be non-negative")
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

	if cmd.DryRun {
		if _, err := api.ValidateSession(ctx, c); err != nil {
			return err
		}
		return cmd.dryRun(ctx, clientDryRunSource(c))
	}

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
		cmd.section("Fetching spaces...")
		spaces, err = api.ListCollections(ctx, c, issues)
		if err != nil {
			// Cancellation or a rejected session must abort the whole
			// export, not be recorded as a skipped section.
			if api.IsFatal(err) {
				return err
			}
			cmd.sectionResult(os.Stderr, "skipped")
			issues.Add(models.SectionSpaces, "", err)
			spaces = nil
		} else {
			cmd.sectionResult(os.Stdout, fmt.Sprintf("%d spaces found", len(spaces)))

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
		cmd.section("Fetching profile...")
		user, err = api.GetUser(ctx, c)
		if err != nil {
			return err
		}
		cmd.sectionResult(os.Stdout, user.Email)
	}

	// === Account (global skills) ===
	// Global skills are account-wide and apply to every request regardless of
	// space, so they are fetched once here rather than attached per space.
	// They are skill configuration like space skills, so --no-spaces suppresses
	// them too, keeping that flag's "skip skill fetching" intent intact.
	var account *models.Account
	if cmd.Spaces {
		cmd.section("Fetching global skills...")
		account, err = api.GetAccount(ctx, c, issues)
		if err != nil {
			// Fatal errors abort; other errors are a skipped section,
			// matching how spaces are handled above.
			if api.IsFatal(err) {
				return err
			}
			cmd.sectionResult(os.Stderr, "skipped")
			issues.Add(models.SectionGlobalSkills, "", err)
			account = nil
		} else {
			cmd.sectionResult(os.Stdout, fmt.Sprintf("%d global skills found", len(account.GlobalSkills)))
		}
	}

	// === Project files and artifacts ===
	// Downloaded before the formats, which link to the saved files.
	files, err := cmd.exportFiles(ctx, clientFileSource(c), spaces, threads, issues)
	if err != nil {
		return err
	}
	newManifest := func(sections []models.SectionFailure) *models.ExportManifest {
		manifest := buildManifest(cmd.Format, threads, threadRefs, spaces, account, threadFailures, sections)
		addFileResults(manifest, spaces, files)
		return manifest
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
			return errors.Join(err, finalizeExport(ctx, jsonExp, newManifest(sections)))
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
	if err := finalizeExport(ctx, jsonExp, newManifest(issues.List())); err != nil {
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
		errs = append(errs, fmt.Errorf("%w: %d items (spaces, skills, files or artifacts) failed; see failed_sections in manifest.json", errIncompleteSections, len(manifest.FailedSections)))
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
