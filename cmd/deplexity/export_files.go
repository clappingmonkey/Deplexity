package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/clappingmonkey/deplexity/internal/api"
	"github.com/clappingmonkey/deplexity/internal/client"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

const reasonTooLarge = "larger than --max-file-size"

// byteSize is a size flag such as "1GiB", "500MB" or "0". K, M, G and T
// without "B" are binary like KiB; KB, MB, GB and TB are decimal.
type byteSize int64

func (b *byteSize) Decode(ctx *kong.DecodeContext) error {
	var s string
	if err := ctx.Scan.PopValueInto("size", &s); err != nil {
		return err
	}
	n, err := parseByteSize(s)
	if err != nil {
		return err
	}
	*b = byteSize(n)
	return nil
}

var byteUnits = map[string]float64{
	"": 1, "b": 1,
	"k": 1 << 10, "kib": 1 << 10, "kb": 1e3,
	"m": 1 << 20, "mib": 1 << 20, "mb": 1e6,
	"g": 1 << 30, "gib": 1 << 30, "gb": 1e9,
	"t": 1 << 40, "tib": 1 << 40, "tb": 1e12,
}

func parseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if i < 0 {
		i = len(s)
	}
	unit, ok := byteUnits[strings.ToLower(strings.TrimSpace(s[i:]))]
	number, err := strconv.ParseFloat(s[:i], 64)
	if !ok || err != nil || i == 0 {
		return 0, fmt.Errorf("invalid size %q (use e.g. 500MB, 1GiB or 0 for no limit)", s)
	}
	n := math.Round(number * unit)
	if n >= math.MaxInt64 {
		return 0, fmt.Errorf("size %q is too large", s)
	}
	if n == 0 && number != 0 {
		// 0 means no limit, so a tiny size must not quietly become one.
		return 0, fmt.Errorf("size %q rounds to 0 bytes; use 0 only for no limit", s)
	}
	return int64(n), nil
}

// formatBytes renders a size for people, in binary units.
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

// fileSource is what file export needs from the API. It is a set of
// functions so tests can run the whole flow without a server.
type fileSource struct {
	listProjectFiles func(ctx context.Context, spaceUUID string) ([]models.ProjectFile, error)
	projectFileURL   func(ctx context.Context, spaceUUID, filePath string) (string, error)
	listArtifacts    func(ctx context.Context) ([]models.Artifact, error)
	artifactURL      func(ctx context.Context, a models.Artifact) (string, error)
	download         func(ctx context.Context, url string, w io.Writer, maxBytes int64) (int64, error)
}

func clientFileSource(c *client.Client) fileSource {
	return fileSource{
		listProjectFiles: func(ctx context.Context, spaceUUID string) ([]models.ProjectFile, error) {
			return api.ListProjectFiles(ctx, c, spaceUUID)
		},
		projectFileURL: func(ctx context.Context, spaceUUID, filePath string) (string, error) {
			return api.ProjectFileURL(ctx, c, spaceUUID, filePath)
		},
		listArtifacts: func(ctx context.Context) ([]models.Artifact, error) { return api.ListArtifacts(ctx, c) },
		artifactURL: func(ctx context.Context, a models.Artifact) (string, error) {
			return api.ArtifactURL(ctx, c, a)
		},
		download: c.Download,
	}
}

func (cmd *ExportCmd) wantProjectFiles() bool { return cmd.Files && cmd.ProjectFiles && cmd.Spaces }
func (cmd *ExportCmd) wantArtifacts() bool    { return cmd.Files && cmd.Artifacts }

// fileExport holds the outcome of exportFiles for the manifest.
type fileExport struct {
	artifacts []models.Artifact
	skipped   []models.SkippedFile
}

// exportFiles lists and downloads the spaces' project files and the
// generated artifacts. Listing comes first, so the size of what follows is
// printed before anything is downloaded. Files are downloaded one at a time,
// each right after its short-lived link is requested. Failures are recorded
// in issues and the export goes on; cancellation and a rejected session
// abort. It fills spaces[i].Files and threads[i].Artifacts for the
// exporters.
func (cmd *ExportCmd) exportFiles(ctx context.Context, src fileSource, spaces []models.Space, threads []models.Thread, issues *api.Issues) (*fileExport, error) {
	result := &fileExport{}
	maxBytes := int64(cmd.MaxFileSize)

	artifacts, artifactsListed, err := cmd.listFiles(ctx, src, spaces, issues)
	if err != nil {
		return nil, err
	}
	result.artifacts = artifacts
	if !cmd.wantProjectFiles() && !artifactsListed {
		return result, nil
	}

	root, err := os.OpenRoot(cmd.Output)
	if err != nil {
		return nil, fmt.Errorf("could not open output directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := cmd.downloadProjectFiles(ctx, src, root, spaces, maxBytes, issues, result); err != nil {
		return nil, err
	}
	if artifactsListed {
		attachArtifacts(result.artifacts, threads)
		if err := cmd.downloadArtifacts(ctx, src, root, result.artifacts, maxBytes, issues, result); err != nil {
			return nil, err
		}
		linkArtifacts(result.artifacts, threads)
		// Written also when the listing is empty, so artifacts deleted
		// upstream leave the index.
		if err := export.WriteArtifactIndex(ctx, root, result.artifacts); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			issues.Add(models.SectionArtifacts, export.ArtifactIndexFile, err)
		}
	}
	return result, nil
}

// listFiles lists each space's project files into spaces[i].Files (non-nil
// once listed) and the artifacts in creation order, printing counts and
// sizes. listed reports whether the artifact listing succeeded. Failures go
// to issues; fatal errors are returned.
func (cmd *ExportCmd) listFiles(ctx context.Context, src fileSource, spaces []models.Space, issues *api.Issues) (artifacts []models.Artifact, listed bool, err error) {
	if cmd.wantProjectFiles() && len(spaces) > 0 {
		cmd.section("Listing project files...")
		count, total, failed := 0, int64(0), 0
		for i := range spaces {
			if spaces[i].UUID == "" {
				continue
			}
			files, err := src.listProjectFiles(ctx, spaces[i].UUID)
			if err != nil {
				if api.IsFatal(err) {
					return nil, false, err
				}
				issues.Add(models.SectionProjectFiles, spaces[i].Name, err)
				failed++
				continue
			}
			// Non-nil marks the space as listed, so its file index is
			// updated even when it has no files left.
			if files == nil {
				files = []models.ProjectFile{}
			}
			spaces[i].Files = files
			for _, f := range files {
				count++
				total += f.Size
			}
		}
		summary := fmt.Sprintf("%d files, %s", count, formatBytes(total))
		if failed > 0 {
			summary += fmt.Sprintf(" (%d spaces could not be listed)", failed)
		}
		cmd.sectionResult(os.Stdout, summary)
	}

	if cmd.wantArtifacts() {
		cmd.section("Listing artifacts...")
		artifacts, err = src.listArtifacts(ctx)
		if err != nil {
			if api.IsFatal(err) {
				return nil, false, err
			}
			cmd.sectionResult(os.Stderr, "skipped")
			issues.Add(models.SectionArtifacts, "", err)
			return nil, false, nil
		}
		slices.SortStableFunc(artifacts, func(a, b models.Artifact) int {
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
		})
		links := 0
		for _, a := range artifacts {
			if api.LinkOnlyArtifact(a.Type) {
				links++
			}
		}
		cmd.sectionResult(os.Stdout, fmt.Sprintf("%d artifacts (%d links only; sizes are known only after download)", len(artifacts), links))
		listed = true
	}
	return artifacts, listed, nil
}

// downloadTally counts what happened to each file for the summary line.
type downloadTally struct{ downloaded, upToDate, skipped, failed int }

func (t downloadTally) String() string {
	return fmt.Sprintf("%d downloaded, %d up to date, %d skipped, %d failed", t.downloaded, t.upToDate, t.skipped, t.failed)
}

// saveDownload requests a fresh link through getURL and streams the file to
// rel. tooLarge reports a file over the size limit, which is skipped rather
// than failed. A wantSize of 0 or more is the listed size (-1 = unknown): a download of any
// other size fails and is not saved, since it would never count as up to
// date.
func saveDownload(ctx context.Context, src fileSource, root *os.Root, rel string, maxBytes, wantSize int64, getURL func(context.Context) (string, error)) (n int64, tooLarge bool, err error) {
	u, err := getURL(ctx)
	if err != nil {
		return 0, false, err
	}
	n, err = export.SaveFile(ctx, root, rel, func(w io.Writer) (int64, error) {
		n, err := src.download(ctx, u, w, maxBytes)
		if err == nil && wantSize >= 0 && n != wantSize {
			return n, fmt.Errorf("downloaded %d bytes, but the space lists %d", n, wantSize)
		}
		return n, err
	})
	if errors.Is(err, client.ErrFileTooLarge) {
		return 0, true, nil
	}
	return n, false, err
}

// claims holds the previous index records that still vouch for a file.
// Records of files about to be overwritten are released and the index is
// published without them before any of those files is touched. Otherwise a
// run interrupted after replacing a file (or whose final index write fails)
// leaves the old record vouching for content it no longer describes, and a
// later run would accept it by size. A release whose publication failed
// stays pending, and every write checks it first (see publish).
type claims[T any] struct {
	records []T
	file    func(T) string
	write   func([]T) error
	pending bool
}

// release drops the records whose file is one of targets, by name or as
// the same file on disk.
func (c *claims[T]) release(placer *export.Placer, targets []string) {
	names := make([]string, len(c.records))
	for i, r := range c.records {
		names[i] = c.file(r)
	}
	overlap := placer.Overlapping(names, targets)
	if !slices.Contains(overlap, true) {
		return
	}
	kept := make([]T, 0, len(c.records))
	for i, r := range c.records {
		if !overlap[i] {
			kept = append(kept, r)
		}
	}
	c.records, c.pending = kept, true
}

// publish writes the index when a release is pending. Call it before every
// write; nothing may be written while it fails.
func (c *claims[T]) publish(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.pending {
		return nil
	}
	if err := c.write(c.records); err != nil {
		return err
	}
	c.pending = false
	return nil
}

// byPath returns the indexes of files ordered by API path, so which of two
// clashing files keeps the plain name does not depend on listing order.
func byPath(files []models.ProjectFile) []int {
	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(files[a].Path, files[b].Path) })
	return order
}

// spaceFilesPlan is what a run does with one space's listed files, indexed
// like the listing. tooLarge, upToDate and pending are in API path order.
type spaceFilesPlan struct {
	planned  []string // local path before placement
	rels     []string // placed local path
	tooLarge []int
	upToDate []int
	pending  []int
}

// planSpaceFiles places each file of one space and decides whether it is
// over the cap, already saved, or to be downloaded. It only reads the disk;
// root may be nil when the output folder does not exist yet.
func (cmd *ExportCmd) planSpaceFiles(root *os.Root, placer *export.Placer, dir string, files []models.ProjectFile, previous *export.ProjectFileIndex, maxBytes int64) spaceFilesPlan {
	// A saved file is reused only for the original path it was saved
	// for: names that clean up alike can map a new file onto it.
	saved := make(map[string]models.ProjectFile, len(previous.Files))
	for _, f := range previous.Files {
		if f.File != "" {
			saved[f.Path] = f
		}
	}
	local := export.ProjectFilePaths(files)
	plan := spaceFilesPlan{planned: make([]string, len(files)), rels: make([]string, len(files))}
	for _, j := range byPath(files) {
		f := files[j]
		if maxBytes > 0 && f.Size > maxBytes {
			plan.tooLarge = append(plan.tooLarge, j)
			continue
		}
		plan.planned[j] = path.Join(dir, local[j])
		plan.rels[j] = placer.Place(plan.planned[j], f.Path)
		placer.Use(plan.rels[j])
		if prev, ok := saved[f.Path]; ok && !cmd.RefreshFiles && prev.File == plan.rels[j] && prev.Size == f.Size && export.FileUpToDate(root, plan.rels[j], f.Size) {
			plan.upToDate = append(plan.upToDate, j)
			continue
		}
		plan.pending = append(plan.pending, j)
	}
	return plan
}

func (cmd *ExportCmd) downloadProjectFiles(ctx context.Context, src fileSource, root *os.Root, spaces []models.Space, maxBytes int64, issues *api.Issues, result *fileExport) error {
	dirs := export.SpaceFileDirs(spaces)
	var tally downloadTally
	started := false
	for i := range spaces {
		files := spaces[i].Files
		if files == nil {
			continue // not listed
		}
		indexPath := export.ProjectFileIndexPath(dirs[i])
		previous, err := export.LoadProjectFileIndex(root, indexPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: %v; downloading the space's files again\n", err)
			previous = &export.ProjectFileIndex{}
		}
		if len(files) == 0 && len(previous.Files) == 0 {
			continue
		}
		if len(files) > 0 && !started {
			fmt.Println("Downloading project files...")
			started = true
		}
		placer := export.NewPlacer(root, dirs[i])
		plan := cmd.planSpaceFiles(root, placer, dirs[i], files, previous, maxBytes)
		for _, j := range plan.tooLarge {
			result.skipped = append(result.skipped, models.SkippedFile{Section: models.SectionProjectFiles, Item: spaces[i].Name + "/" + files[j].Path, Size: files[j].Size, Reason: reasonTooLarge})
			tally.skipped++
		}
		for _, j := range plan.upToDate {
			files[j].File = plan.rels[j]
			tally.upToDate++
		}
		planned, rels, pending := plan.planned, plan.rels, plan.pending
		targets := make([]string, len(pending))
		for k, j := range pending {
			targets[k] = rels[j]
		}
		kept := &claims[models.ProjectFile]{
			records: previous.Files,
			file:    func(f models.ProjectFile) string { return f.File },
			write: func(records []models.ProjectFile) error {
				return export.WriteProjectFileIndex(ctx, root, indexPath, records)
			},
		}
		kept.release(placer, targets)
		if err := kept.publish(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			issues.Add(models.SectionProjectFiles, indexPath, err)
			tally.failed += len(pending)
			continue
		}
		for _, j := range pending {
			if err := ctx.Err(); err != nil {
				return err
			}
			f := &files[j]
			item := spaces[i].Name + "/" + f.Path
			// An earlier download this run may have created a file that
			// this path (or one of its folders) names too, e.g. both were
			// new, so neither existed when they were placed. Move aside,
			// and release any record for the new target before writing.
			if placer.Taken(rels[j], f.Path) {
				rels[j] = placer.Place(planned[j], f.Path)
				placer.Use(rels[j])
				kept.release(placer, rels[j:j+1])
			}
			if err := kept.publish(ctx); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				issues.Add(models.SectionProjectFiles, item, err)
				tally.failed++
				continue
			}
			rel := rels[j]
			fmt.Printf("  %s (%s)\n", api.DisplayText(item), formatBytes(f.Size))
			_, tooLarge, err := saveDownload(ctx, src, root, rel, maxBytes, f.Size, func(ctx context.Context) (string, error) {
				return src.projectFileURL(ctx, spaces[i].UUID, f.Path)
			})
			switch {
			case err != nil && api.IsFatal(err):
				return err
			case err != nil:
				issues.Add(models.SectionProjectFiles, item, err)
				tally.failed++
			case tooLarge:
				result.skipped = append(result.skipped, models.SkippedFile{Section: models.SectionProjectFiles, Item: item, Size: f.Size, Reason: reasonTooLarge})
				tally.skipped++
			default:
				f.File = rel
				tally.downloaded++
			}
			placer.Use(rel)
		}
		if err := export.WriteProjectFileIndex(ctx, root, indexPath, files); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			issues.Add(models.SectionProjectFiles, indexPath, err)
		}
	}
	if started {
		fmt.Println("  " + tally.String())
	}
	return nil
}

// artifactsPlan is what a run does with the listed artifacts, indexed like
// the listing. Link-only artifacts and those without a location are never
// up to date and are not targets.
type artifactsPlan struct {
	saved    map[string]models.Artifact // previous index entries with a file, by ID
	planned  []string                   // local path before placement
	paths    []string                   // placed local path
	upToDate []bool
	tooLarge []bool   // saved before, but larger than maxBytes (sizes are known only once saved)
	targets  []string // paths that will be written
}

// planArtifacts places each downloadable artifact and decides whether it is
// already saved, or saved but over maxBytes. It only reads the disk; root may
// be nil when the output folder does not exist yet.
func (cmd *ExportCmd) planArtifacts(root *os.Root, placer *export.Placer, artifacts []models.Artifact, previous *export.ArtifactIndex, maxBytes int64) artifactsPlan {
	plan := artifactsPlan{
		saved:    make(map[string]models.Artifact, len(previous.Artifacts)),
		paths:    export.ArtifactPaths(artifacts),
		upToDate: make([]bool, len(artifacts)),
		tooLarge: make([]bool, len(artifacts)),
	}
	for _, a := range previous.Artifacts {
		if a.File != "" {
			plan.saved[a.ID] = a
		}
	}
	plan.planned = slices.Clone(plan.paths)
	for i, a := range artifacts {
		if api.LinkOnlyArtifact(a.Type) || a.Location == "" {
			continue
		}
		plan.paths[i] = placer.Place(plan.paths[i], a.ID)
		placer.Use(plan.paths[i])
		if prev, ok := plan.saved[a.ID]; ok && !cmd.RefreshFiles && prev.File == plan.paths[i] && export.FileUpToDate(root, plan.paths[i], prev.Size) {
			if maxBytes > 0 && prev.Size > maxBytes {
				plan.tooLarge[i] = true
			} else {
				plan.upToDate[i] = true
			}
			continue
		}
		plan.targets = append(plan.targets, plan.paths[i])
	}
	return plan
}

func (cmd *ExportCmd) downloadArtifacts(ctx context.Context, src fileSource, root *os.Root, artifacts []models.Artifact, maxBytes int64, issues *api.Issues, result *fileExport) error {
	previous, err := export.LoadArtifactIndex(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: %v; downloading all artifacts again\n", err)
		previous = &export.ArtifactIndex{}
	}
	placer := export.NewPlacer(root, path.Dir(export.ArtifactIndexFile))
	plan := cmd.planArtifacts(root, placer, artifacts, previous, maxBytes)
	saved, paths, planned, upToDate, targets := plan.saved, plan.paths, plan.planned, plan.upToDate, plan.targets
	var tally downloadTally
	var failed []failedArtifact
	started := false

	// Every downloadable artifact that is not up to date may be
	// overwritten below; records for those paths are released first (see
	// claims). The loop below uses the up-to-date answers from the plan.
	kept := &claims[models.Artifact]{
		records: previous.Artifacts,
		file:    func(a models.Artifact) string { return a.File },
		write: func(records []models.Artifact) error {
			return export.WriteArtifactIndex(ctx, root, records)
		},
	}
	kept.release(placer, targets)
	if err := kept.publish(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		issues.Add(models.SectionArtifacts, export.ArtifactIndexFile, err)
		return nil
	}
	// place moves an artifact off a path that an earlier download this run
	// turned into another artifact's file (or folder), releasing records for
	// the new target, and publishes any pending release before the write.
	place := func(i int) error {
		if placer.Taken(paths[i], artifacts[i].ID) {
			paths[i] = placer.Place(planned[i], artifacts[i].ID)
			placer.Use(paths[i])
			kept.release(placer, paths[i:i+1])
		}
		return kept.publish(ctx)
	}

	for i := range artifacts {
		a := &artifacts[i]
		if api.LinkOnlyArtifact(a.Type) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !started {
			fmt.Println("Downloading artifacts...")
			started = true
		}
		item := cmp.Or(a.Filename, a.ID)
		if a.Location == "" {
			issues.Add(models.SectionArtifacts, item, errors.New("the artifact has no download location"))
			tally.failed++
			continue
		}
		rel := paths[i]
		if plan.tooLarge[i] {
			result.skipped = append(result.skipped, models.SkippedFile{Section: models.SectionArtifacts, Item: item, Size: saved[a.ID].Size, Reason: reasonTooLarge})
			tally.skipped++
			continue
		}
		if upToDate[i] {
			prev := saved[a.ID]
			a.File, a.Size = rel, prev.Size
			tally.upToDate++
			continue
		}
		err := place(i)
		if err == nil {
			fmt.Printf("  %s\n", paths[i])
			err = saveArtifact(ctx, src, root, a, paths[i], maxBytes, &tally, result)
			placer.Use(paths[i])
		}
		switch {
		case err != nil && api.IsFatal(err):
			// Cancellation, timeout, or a dead session (e.g. the re-listing
			// below also 403s): abort. A per-artifact 403 from download-asset
			// is NOT classified fatal here — see the artifactURL wrapper.
			return err
		case err != nil:
			failed = append(failed, failedArtifact{i, err})
		}
	}

	// Locations come from the listing and may have expired by the time a
	// long export reaches them. List again once and retry what failed.
	if len(failed) > 0 {
		fresh, err := src.listArtifacts(ctx)
		if err != nil && api.IsFatal(err) {
			return err
		}
		locations := make(map[string]string, len(fresh))
		for _, a := range fresh {
			locations[a.ID] = a.Location
		}
		for _, f := range failed {
			a := &artifacts[f.index]
			loc := locations[a.ID]
			if err == nil && loc != "" {
				a.Location = loc
				if f.err = place(f.index); f.err == nil {
					fmt.Printf("  %s (retry)\n", paths[f.index])
					f.err = saveArtifact(ctx, src, root, a, paths[f.index], maxBytes, &tally, result)
					placer.Use(paths[f.index])
				}
				if f.err != nil && api.IsFatal(f.err) {
					return f.err
				}
			}
			if f.err != nil {
				issues.Add(models.SectionArtifacts, cmp.Or(a.Filename, a.ID), f.err)
				tally.failed++
			}
		}
	}
	if started {
		fmt.Println("  " + tally.String())
	}
	return nil
}

type failedArtifact struct {
	index int
	err   error
}

// errArtifactLink wraps a per-artifact download-link failure (a 403 from
// /rest/deeper-research/download-asset for one stale or inaccessible
// Location). It intentionally has no Unwrap method, so errors.Is and
// api.IsFatal cannot see the inner ErrNotAuthenticated: the artifact is
// retried with a fresh Location (or recorded as skipped) instead of
// aborting the whole export. A genuine dead session is still caught
// because the re-listing in the retry path calls listArtifacts directly,
// which keeps returning the raw ErrNotAuthenticated.
type errArtifactLink struct{ err error }

func (e errArtifactLink) Error() string { return e.err.Error() }

// saveArtifact downloads one artifact and records a save or a skip. Errors
// are returned for the caller to retry or record.
func saveArtifact(ctx context.Context, src fileSource, root *os.Root, a *models.Artifact, rel string, maxBytes int64, tally *downloadTally, result *fileExport) error {
	n, tooLarge, err := saveDownload(ctx, src, root, rel, maxBytes, -1, func(ctx context.Context) (string, error) {
		u, err := src.artifactURL(ctx, *a)
		if errors.Is(err, client.ErrNotAuthenticated) {
			// Per-artifact 403 from download-asset: this one Location is stale
			// or inaccessible, not a dead session. Wrap it so api.IsFatal stays
			// false and the retry/skip path runs. Cancellation, timeout, and
			// any other error pass through untouched and still abort.
			return "", errArtifactLink{err}
		}
		return u, err
	})
	switch {
	case err != nil:
		return err
	case tooLarge:
		result.skipped = append(result.skipped, models.SkippedFile{Section: models.SectionArtifacts, Item: cmp.Or(a.Filename, a.ID), Reason: reasonTooLarge})
		tally.skipped++
	default:
		a.File, a.Size = rel, n
		tally.downloaded++
	}
	return nil
}

// attachArtifacts sets the thread UUID of each artifact that came from an
// exported thread, matching the artifact's context UUID.
func attachArtifacts(artifacts []models.Artifact, threads []models.Thread) {
	byContext := make(map[string]int, len(threads))
	for i := range threads {
		if threads[i].ContextUUID != "" {
			byContext[threads[i].ContextUUID] = i
		}
	}
	for i := range artifacts {
		ti, ok := byContext[artifacts[i].ContextUUID]
		if artifacts[i].ContextUUID == "" || !ok {
			continue
		}
		artifacts[i].ThreadUUID = threads[ti].UUID
	}
}

// linkArtifacts copies each artifact, with its saved file, into its thread
// for the Markdown list (in creation order). Called after downloading so the
// links point at saved files.
func linkArtifacts(artifacts []models.Artifact, threads []models.Thread) {
	byUUID := make(map[string]int, len(threads))
	for i := range threads {
		threads[i].Artifacts = nil
		byUUID[threads[i].UUID] = i
	}
	for _, a := range artifacts {
		if ti, ok := byUUID[a.ThreadUUID]; ok && a.ThreadUUID != "" {
			threads[ti].Artifacts = append(threads[ti].Artifacts, a)
		}
	}
}

// addFileResults records downloaded files and skipped files in the manifest.
func addFileResults(manifest *models.ExportManifest, spaces []models.Space, files *fileExport) {
	for _, s := range spaces {
		for _, f := range s.Files {
			if f.File != "" {
				manifest.Counts.ProjectFiles++
			}
		}
	}
	if files == nil {
		return
	}
	manifest.Counts.Artifacts = len(files.artifacts)
	manifest.SkippedFiles = files.skipped
}
