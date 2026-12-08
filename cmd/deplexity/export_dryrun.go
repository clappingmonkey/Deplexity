package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/clappingmonkey/deplexity/internal/api"
	"github.com/clappingmonkey/deplexity/internal/client"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

var errDryRunIncomplete = errors.New("dry run incomplete")

// dryRunListLimit is how many items a dry run lists per category without -v.
const dryRunListLimit = 20

// dryRunSource is what a dry run reads from the API: listings only, never
// thread details or download links.
type dryRunSource struct {
	listThreads listThreadsFunc
	listSpaces  func(context.Context) ([]models.Space, error)
	files       fileSource
}

func clientDryRunSource(c *client.Client) dryRunSource {
	return dryRunSource{
		listThreads: func(ctx context.Context, onProgress func(int)) ([]models.Thread, error) {
			return api.ListThreads(ctx, c, onProgress)
		},
		listSpaces: func(ctx context.Context) ([]models.Space, error) { return api.ListSpaces(ctx, c) },
		files:      clientFileSource(c),
	}
}

// dryRunCategory is one line of the dry-run summary plus the items it would
// work on.
type dryRunCategory struct {
	name    string
	summary string
	items   []string
}

// dryRun shows what an export would fetch, download and render, with the
// sizes the listings give, and writes nothing: no output folder, no thread
// index, no manifest. It uses the cached thread list and details like a
// real run, lists spaces without their details, and lists project files and
// artifacts. Listing failures make it exit non-zero.
func (cmd *ExportCmd) dryRun(ctx context.Context, src dryRunSource) error {
	cmd.DryRun = true // the shared listing code checks it before writing
	fmt.Printf("Dry run: nothing is written to %s\n\n", cmd.Output)

	root, err := os.OpenRoot(cmd.Output)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		root = nil // everything is new
	case err != nil:
		return fmt.Errorf("could not open output directory: %w", err)
	default:
		defer func() { _ = root.Close() }()
	}

	issues := &api.Issues{}
	var report []dryRunCategory

	var cached []models.Thread // complete details on disk, for PDFs
	var fetch []string
	newThreads := 0
	if cmd.Threads {
		jsonExp := &export.JSONExporter{OutputDir: cmd.Output}
		refs, err := cmd.fetchThreadIndex(ctx, jsonExp, src.listThreads)
		if err != nil {
			if api.IsFatal(err) {
				return err
			}
			return fmt.Errorf("%w: %w", errDryRunIncomplete, err)
		}
		for _, ref := range refs {
			if err := ctx.Err(); err != nil {
				return err
			}
			thread, loadErr := jsonExp.LoadCompleteThread(ref)
			if !needsThreadFetch(cmd.Refresh, ref, thread, loadErr) {
				applyThreadRefMetadata(thread, ref)
				cached = append(cached, *thread)
				continue
			}
			state := "update"
			if errors.Is(loadErr, fs.ErrNotExist) {
				state = "new"
				newThreads++
			}
			fetch = append(fetch, fmt.Sprintf("%s (%s)", api.DisplayText(threadLabel(ref.Title, ref.UUID)), state))
		}
		report = append(report, dryRunCategory{
			name:    "Threads",
			summary: fmt.Sprintf("%d listed: %d to fetch (%d new), %d up to date", len(refs), len(fetch), newThreads, len(cached)),
			items:   fetch,
		})
	}

	var spaces []models.Space
	if cmd.Spaces {
		cmd.section("Listing spaces...")
		spaces, err = src.listSpaces(ctx)
		if err != nil {
			if api.IsFatal(err) {
				return err
			}
			cmd.sectionResult(os.Stderr, "skipped")
			issues.Add(models.SectionSpaces, "", err)
			spaces = nil
		} else {
			cmd.sectionResult(os.Stdout, fmt.Sprintf("%d spaces found", len(spaces)))
			names := make([]string, len(spaces))
			for i, s := range spaces {
				names[i] = api.DisplayText(threadLabel(s.Name, s.UUID))
			}
			report = append(report, dryRunCategory{
				name:    "Spaces",
				summary: fmt.Sprintf("%d (details, skills and the profile are fetched only by a real export)", len(spaces)),
				items:   names,
			})
		}
	}

	artifacts, artifactsListed, err := cmd.listFiles(ctx, src.files, spaces, issues)
	if err != nil {
		return err
	}
	if cmd.wantProjectFiles() && spaces != nil {
		c, err := cmd.dryRunProjectFiles(ctx, root, spaces)
		if err != nil {
			return err
		}
		report = append(report, c)
	}
	if artifactsListed {
		report = append(report, cmd.dryRunArtifacts(root, artifacts))
	}

	if slices.Contains(cmd.Format, "pdf") && cmd.Threads {
		c, err := cmd.dryRunPDFs(ctx, cached, newThreads, len(fetch)-newThreads)
		if err != nil {
			return err
		}
		report = append(report, c)
	}

	// A listing can succeed after cancel; never report a canceled run as done.
	if err := ctx.Err(); err != nil {
		return err
	}

	fmt.Println("\nDry run summary:")
	for _, c := range report {
		fmt.Printf("  %-14s %s\n", c.name+":", c.summary)
		cmd.printDryRunItems(c.items)
	}

	if n := len(issues.List()); n > 0 {
		return fmt.Errorf("%w: %d items could not be listed (see the warnings above); nothing was written", errDryRunIncomplete, n)
	}
	fmt.Println("\nDry run complete; nothing was written.")
	return nil
}

// maxLabelRunes caps a thread title in dry-run lists; titles are often the
// whole first question.
const maxLabelRunes = 100

// threadLabel is the title on one line, shortened, or the UUID when empty.
func threadLabel(title, uuid string) string {
	label := strings.Join(strings.Fields(title), " ")
	if label == "" {
		return uuid
	}
	if r := []rune(label); len(r) > maxLabelRunes {
		label = strings.TrimRight(string(r[:maxLabelRunes-1]), " ") + "…"
	}
	return label
}

func (cmd *ExportCmd) dryRunProjectFiles(ctx context.Context, root *os.Root, spaces []models.Space) (dryRunCategory, error) {
	maxBytes := int64(cmd.MaxFileSize)
	dirs := export.SpaceFileDirs(spaces)
	var items []string
	var pendingBytes, largeBytes int64
	pending, upToDate, tooLarge, unlisted := 0, 0, 0, 0
	for i := range spaces {
		if err := ctx.Err(); err != nil {
			return dryRunCategory{}, err
		}
		files := spaces[i].Files
		if files == nil && spaces[i].UUID != "" { // listing failed (an empty listing is non-nil)
			unlisted++
			items = append(items, fmt.Sprintf("%s (files could not be listed)", api.DisplayText(spaces[i].Name)))
			continue
		}
		if len(files) == 0 {
			continue
		}
		previous, err := export.LoadProjectFileIndex(root, export.ProjectFileIndexPath(dirs[i]))
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: %v; the space's files would be downloaded again\n", err)
			previous = &export.ProjectFileIndex{}
		}
		plan := cmd.planSpaceFiles(root, export.NewPlacer(root, dirs[i]), dirs[i], files, previous, maxBytes)
		upToDate += len(plan.upToDate)
		for _, j := range plan.pending {
			pending++
			pendingBytes += files[j].Size
			items = append(items, fmt.Sprintf("%s (%s)", api.DisplayText(path.Join(spaces[i].Name, files[j].Path)), formatBytes(files[j].Size)))
		}
		for _, j := range plan.tooLarge {
			tooLarge++
			largeBytes += files[j].Size
			items = append(items, fmt.Sprintf("%s (%s, over --max-file-size, skipped)", api.DisplayText(path.Join(spaces[i].Name, files[j].Path)), formatBytes(files[j].Size)))
		}
	}
	summary := fmt.Sprintf("%d to download (%s), %d up to date", pending, formatBytes(pendingBytes), upToDate)
	if tooLarge > 0 {
		summary += fmt.Sprintf(", %d over --max-file-size (%s)", tooLarge, formatBytes(largeBytes))
	}
	if unlisted > 0 {
		summary += fmt.Sprintf(", %d spaces not listed", unlisted)
	}
	return dryRunCategory{name: "Project files", summary: summary, items: items}, nil
}

func (cmd *ExportCmd) dryRunArtifacts(root *os.Root, artifacts []models.Artifact) dryRunCategory {
	previous, err := export.LoadArtifactIndex(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: %v; all artifacts would be downloaded again\n", err)
		previous = &export.ArtifactIndex{}
	}
	plan := cmd.planArtifacts(root, export.NewPlacer(root, path.Dir(export.ArtifactIndexFile)), artifacts, previous, int64(cmd.MaxFileSize))
	var items []string
	pending, upToDate, links, tooLarge, noLocation := 0, 0, 0, 0, 0
	for i, a := range artifacts {
		switch {
		case api.LinkOnlyArtifact(a.Type):
			links++
		case a.Location == "":
			noLocation++
			items = append(items, fmt.Sprintf("%s (no download location; would fail)", api.DisplayText(plan.paths[i])))
		case plan.tooLarge[i]:
			tooLarge++
			items = append(items, fmt.Sprintf("%s (%s, over --max-file-size, skipped)", api.DisplayText(plan.paths[i]), formatBytes(plan.saved[a.ID].Size)))
		case plan.upToDate[i]:
			upToDate++
		default:
			pending++
			items = append(items, api.DisplayText(plan.paths[i]))
		}
	}
	summary := fmt.Sprintf("%d to download (sizes are known only after download), %d up to date, %d links only", pending, upToDate, links)
	if tooLarge > 0 {
		summary += fmt.Sprintf(", %d over --max-file-size", tooLarge)
	}
	if noLocation > 0 {
		summary += fmt.Sprintf(", %d without a download location", noLocation)
	}
	return dryRunCategory{name: "Artifacts", summary: summary, items: items}
}

// dryRunPDFs counts the PDFs a run would render: each cached thread whose
// PDF is missing or out of date, and every new thread. An updated thread is
// rendered only if its content changed, which is known only after fetching
// (unless --force-pdf renders it anyway).
func (cmd *ExportCmd) dryRunPDFs(ctx context.Context, cached []models.Thread, newThreads, updated int) (dryRunCategory, error) {
	exp := export.NewPDFExporter(cmd.Output)
	var items []string
	upToDate := 0
	for i := range cached {
		if err := ctx.Err(); err != nil {
			return dryRunCategory{}, err
		}
		if !cmd.ForcePDF {
			fingerprint, err := export.ThreadPDFFingerprint(&cached[i])
			if err != nil {
				return dryRunCategory{}, err
			}
			if exp.PDFUpToDate(&cached[i], fingerprint) {
				upToDate++
				continue
			}
		}
		items = append(items, api.DisplayText(threadLabel(cached[i].Title, cached[i].UUID)))
	}
	render := len(items) + newThreads
	if cmd.ForcePDF {
		render += updated
		updated = 0
	}
	summary := fmt.Sprintf("%d to render, %d up to date", render, upToDate)
	if newThreads > 0 || (cmd.ForcePDF && render > len(items)) {
		summary += fmt.Sprintf(" (%d of them after fetching, listed under Threads)", render-len(items))
	}
	if updated > 0 {
		summary += fmt.Sprintf(", %d decided after fetching (rendered only if the content changed)", updated)
	}
	return dryRunCategory{name: "PDFs", summary: summary, items: items}, nil
}

func (cmd *ExportCmd) printDryRunItems(items []string) {
	shown := items
	if !cmd.verbose && len(items) > dryRunListLimit {
		shown = items[:dryRunListLimit]
	}
	for _, item := range shown {
		fmt.Printf("      %s\n", item)
	}
	if n := len(items) - len(shown); n > 0 {
		fmt.Printf("      ... and %d more (use -v to list all)\n", n)
	}
}
