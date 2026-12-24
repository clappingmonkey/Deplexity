package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/clappingmonkey/deplexity/internal/api"
	"github.com/clappingmonkey/deplexity/internal/client"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

func TestParseByteSize(t *testing.T) {
	tests := map[string]int64{
		"0":       0,
		"1024":    1024,
		"1GiB":    1 << 30,
		"1G":      1 << 30,
		"1gb":     1e9,
		"500MB":   500e6,
		"1.5 KiB": 1536,
		"2TiB":    2 << 40,
	}
	for in, want := range tests {
		got, err := parseByteSize(in)
		if err != nil || got != want {
			t.Errorf("parseByteSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "GB", "-1", "1XB", "1.2.3MB", "99999999TB", "0.4", "0.1B"} {
		if _, err := parseByteSize(bad); err == nil {
			t.Errorf("parseByteSize(%q) accepted", bad)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 1 << 30: "1.0 GiB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

// fakeFiles serves project files and artifacts from memory. Contents are
// keyed by the download URL that the link functions hand out.
type fakeFiles struct {
	files     map[string][]models.ProjectFile // space UUID -> files
	artifacts []models.Artifact
	contents  map[string]string // download URL -> body
	listErr   map[string]error  // space UUID -> listing error
	urlErr    map[string]error  // file path or artifact ID -> link error
	downloads []string
}

func (f *fakeFiles) source() fileSource {
	return fileSource{
		listProjectFiles: func(_ context.Context, space string) ([]models.ProjectFile, error) {
			if err := f.listErr[space]; err != nil {
				return nil, err
			}
			return append([]models.ProjectFile(nil), f.files[space]...), nil
		},
		projectFileURL: func(_ context.Context, space, p string) (string, error) {
			if err := f.urlErr[p]; err != nil {
				return "", err
			}
			return "https://dl.test/" + space + "/" + p, nil
		},
		listArtifacts: func(context.Context) ([]models.Artifact, error) {
			return append([]models.Artifact(nil), f.artifacts...), nil
		},
		artifactURL: func(_ context.Context, a models.Artifact) (string, error) {
			if err := f.urlErr[a.ID]; err != nil {
				return "", err
			}
			return "https://dl.test/artifact/" + a.ID, nil
		},
		download: func(_ context.Context, u string, w io.Writer, maxBytes int64) (int64, error) {
			f.downloads = append(f.downloads, u)
			body, ok := f.contents[u]
			if !ok {
				return 0, errors.New("404")
			}
			if maxBytes > 0 && int64(len(body)) > maxBytes {
				return 0, fmt.Errorf("%w (limit %d bytes)", client.ErrFileTooLarge, maxBytes)
			}
			n, err := io.WriteString(w, body)
			return int64(n), err
		},
	}
}

func newFileTestCmd(t *testing.T) *ExportCmd {
	t.Helper()
	return &ExportCmd{Output: t.TempDir(), Spaces: true, Files: true, ProjectFiles: true, Artifacts: true, MaxFileSize: 1 << 20}
}

func TestExportFilesDownloadsAndSkips(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.MaxFileSize = 10
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	f := &fakeFiles{
		files: map[string][]models.ProjectFile{
			"space-1": {{Path: "docs/Notes.md", Size: 5}, {Path: "big.bin", Size: 11}},
		},
		artifacts: []models.Artifact{
			{ID: "img", Type: "GENERATED_IMAGE", Filename: "pic.png", ContextUUID: "ctx-1", CreatedAt: day, Location: "s3://x"},
			{ID: "link", Type: "EXTERNAL_URL", URL: "https://example.test", ContextUUID: "ctx-1"},
			{ID: "huge", Type: "APP", Filename: "app.html", CreatedAt: day, Location: "s3://y"},
			{ID: "gone", Type: "CHART", Filename: "c.png", CreatedAt: day, Location: "s3://z"},
		},
		contents: map[string]string{
			"https://dl.test/space-1/docs/Notes.md": "notes",
			"https://dl.test/artifact/img":          "png!",
			"https://dl.test/artifact/huge":         "this is more than ten bytes",
		},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "Research"}}
	threads := []models.Thread{{UUID: "t1", ContextUUID: "ctx-1"}, {UUID: "t2", ContextUUID: "ctx-2"}}
	issues := &api.Issues{}

	res, err := cmd.exportFiles(context.Background(), f.source(), spaces, threads, issues)
	if err != nil {
		t.Fatal(err)
	}

	filesDir := export.SpaceFileDirs(spaces)[0]
	if got := spaces[0].Files[0].File; got != filesDir+"/docs/Notes.md" {
		t.Errorf("saved path = %q", got)
	}
	if data, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(filesDir), "docs", "Notes.md")); err != nil || string(data) != "notes" {
		t.Errorf("project file = %q, %v", data, err)
	}
	if spaces[0].Files[1].File != "" {
		t.Error("file over the limit was saved")
	}
	for _, d := range f.downloads {
		if strings.Contains(d, "big.bin") {
			t.Error("file over the declared limit was downloaded")
		}
	}

	if len(res.skipped) != 2 {
		t.Fatalf("skipped = %+v, want big.bin and the app", res.skipped)
	}
	if res.skipped[0].Item != "Research/big.bin" || res.skipped[0].Size != 11 || res.skipped[1].Section != models.SectionArtifacts {
		t.Errorf("skipped = %+v", res.skipped)
	}
	if _, err := os.Stat(filepath.Join(cmd.Output, "artifacts", "app")); err == nil {
		entries, _ := os.ReadDir(filepath.Join(cmd.Output, "artifacts", "app"))
		if len(entries) > 0 {
			t.Errorf("partial artifact left behind: %v", entries)
		}
	}

	// The artifact without content failed; nothing else did.
	failed := issues.List()
	if len(failed) != 1 || failed[0].Section != models.SectionArtifacts || failed[0].Item != "c.png" {
		t.Errorf("failures = %+v", failed)
	}

	if got := len(threads[0].Artifacts); got != 2 {
		t.Fatalf("thread artifacts = %d, want 2", got)
	}
	if threads[0].Artifacts[0].URL == "" || threads[0].Artifacts[1].File != "artifacts/generated_image/2026-03-04-pic.png" {
		t.Errorf("thread artifacts = %+v", threads[0].Artifacts)
	}
	if len(threads[1].Artifacts) != 0 {
		t.Errorf("unrelated thread got artifacts: %+v", threads[1].Artifacts)
	}

	idx, err := export.LoadArtifactIndex(openRoot(t, cmd.Output))
	if err != nil || len(idx.Artifacts) != 4 {
		t.Fatalf("index = %+v, %v", idx, err)
	}

	manifest := &models.ExportManifest{}
	addFileResults(manifest, spaces, res)
	if manifest.Counts.ProjectFiles != 1 || manifest.Counts.Artifacts != 4 || len(manifest.SkippedFiles) != 2 {
		t.Errorf("manifest = %+v", manifest)
	}

	// A second run downloads nothing that is already saved.
	f.downloads = nil
	spaces = []models.Space{{UUID: "space-1", Name: "Research"}}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, threads, &api.Issues{}); err != nil {
		t.Fatal(err)
	}
	for _, d := range f.downloads {
		if strings.HasSuffix(d, "Notes.md") || strings.HasSuffix(d, "/img") {
			t.Errorf("downloaded again: %s", d)
		}
	}
	if spaces[0].Files[0].File == "" {
		t.Error("up-to-date file not recorded as saved")
	}
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// A new file whose name cleans up to the local name of an earlier file must
// not be taken for it, even with the same size.
func TestExportFilesCollisionNotReused(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Artifacts = false
	f := &fakeFiles{
		files:    map[string][]models.ProjectFile{"space-1": {{Path: "a?b", Size: 3}}},
		contents: map[string]string{"https://dl.test/space-1/a?b": "OLD", "https://dl.test/space-1/a:b": "NEW"},
	}
	run := func() []models.Space {
		t.Helper()
		spaces := []models.Space{{UUID: "space-1", Name: "S"}}
		if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
			t.Fatal(err)
		}
		return spaces
	}
	first := run()[0].Files[0].File

	f.files["space-1"] = []models.ProjectFile{{Path: "a?b", Size: 3}, {Path: "a:b", Size: 3}}
	f.downloads = nil
	spaces := run()
	byPath := map[string]string{}
	for _, file := range spaces[0].Files {
		byPath[file.Path] = file.File
	}
	if byPath["a:b"] == byPath["a?b"] {
		t.Fatalf("both files saved to %q", byPath["a:b"])
	}
	for p, want := range map[string]string{"a:b": "NEW", "a?b": "OLD"} {
		data, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(byPath[p])))
		if err != nil || string(data) != want {
			t.Errorf("%s at %s = %q, %v; want %q", p, byPath[p], data, err, want)
		}
	}
	if byPath["a:b"] == first && !slices.Contains(f.downloads, "https://dl.test/space-1/a:b") {
		t.Error("new file took over the earlier file's name without being downloaded")
	}
}

func TestExportFilesEmptyListingClearsIndexes(t *testing.T) {
	cmd := newFileTestCmd(t)
	f := &fakeFiles{
		files:     map[string][]models.ProjectFile{"space-1": {{Path: "a.txt", Size: 1}}},
		artifacts: []models.Artifact{{ID: "img", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "s3://x"}},
		contents:  map[string]string{"https://dl.test/space-1/a.txt": "a", "https://dl.test/artifact/img": "png"},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "S"}}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
		t.Fatal(err)
	}
	f.files, f.artifacts = map[string][]models.ProjectFile{}, nil
	spaces = []models.Space{{UUID: "space-1", Name: "S"}}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
		t.Fatal(err)
	}
	root := openRoot(t, cmd.Output)
	if idx, err := export.LoadArtifactIndex(root); err != nil || len(idx.Artifacts) != 0 {
		t.Errorf("artifact index = %+v, %v", idx, err)
	}
	idx, err := export.LoadProjectFileIndex(root, export.ProjectFileIndexPath(export.SpaceFileDirs(spaces)[0]))
	if err != nil || len(idx.Files) != 0 {
		t.Errorf("file index = %+v, %v", idx, err)
	}
}

func TestExportFilesArtifactEdgeCases(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Spaces = false
	cmd.MaxFileSize = 0
	f := &fakeFiles{
		artifacts: []models.Artifact{
			{ID: "big", Type: "APP", Filename: "big.html", Location: "s3://big"},
			{ID: "empty", Type: "CODE_FILE", Filename: "empty.txt", Location: "s3://empty"},
			{ID: "nowhere", Type: "PDF_FILE", Filename: "lost.pdf"},
			{ID: "link", Type: "EXTERNAL_URL"},
		},
		contents: map[string]string{"https://dl.test/artifact/big": "0123456789abc", "https://dl.test/artifact/empty": ""},
	}
	issues := &api.Issues{}
	if _, err := cmd.exportFiles(context.Background(), f.source(), nil, nil, issues); err != nil {
		t.Fatal(err)
	}
	if failed := issues.List(); len(failed) != 1 || failed[0].Item != "lost.pdf" {
		t.Errorf("failures = %+v, want only the artifact without a location", failed)
	}

	// Saved files are reused, also an empty one, but a smaller limit still
	// skips a saved file that is too large.
	cmd.MaxFileSize = 10
	f.downloads = nil
	res, err := cmd.exportFiles(context.Background(), f.source(), nil, nil, &api.Issues{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.downloads) != 0 {
		t.Errorf("downloaded again: %v", f.downloads)
	}
	if len(res.skipped) != 1 || res.skipped[0].Item != "big.html" || res.skipped[0].Size != 13 {
		t.Errorf("skipped = %+v", res.skipped)
	}
	for _, a := range res.artifacts {
		if a.ID == "big" && a.File != "" {
			t.Error("artifact over the limit still linked")
		}
		if a.ID == "empty" && a.File == "" {
			t.Error("empty artifact not reused")
		}
	}
}

func TestExportFilesAbortsOnFatalErrors(t *testing.T) {
	for _, fatal := range []error{client.ErrNotAuthenticated, context.Canceled} {
		cmd := newFileTestCmd(t)
		f := &fakeFiles{
			files:  map[string][]models.ProjectFile{"space-1": {{Path: "a.txt", Size: 1}}},
			urlErr: map[string]error{"a.txt": fatal},
		}
		_, err := cmd.exportFiles(context.Background(), f.source(), []models.Space{{UUID: "space-1"}}, nil, &api.Issues{})
		if !errors.Is(err, fatal) {
			t.Errorf("err = %v, want %v", err, fatal)
		}

		f = &fakeFiles{listErr: map[string]error{"space-1": fatal}}
		_, err = cmd.exportFiles(context.Background(), f.source(), []models.Space{{UUID: "space-1"}}, nil, &api.Issues{})
		if !errors.Is(err, fatal) {
			t.Errorf("listing err = %v, want %v", err, fatal)
		}
	}
}

func TestExportFilesRecordsListingFailures(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Artifacts = false
	f := &fakeFiles{listErr: map[string]error{"space-1": errors.New("HTTP 500")}}
	issues := &api.Issues{}
	if _, err := cmd.exportFiles(context.Background(), f.source(), []models.Space{{UUID: "space-1", Name: "S"}}, nil, issues); err != nil {
		t.Fatal(err)
	}
	if failed := issues.List(); len(failed) != 1 || failed[0].Section != models.SectionProjectFiles || failed[0].Item != "S" {
		t.Errorf("failures = %+v", failed)
	}
	if _, err := os.Stat(filepath.Join(cmd.Output, "artifacts")); !os.IsNotExist(err) {
		t.Errorf("artifacts folder created with --no-artifacts: %v", err)
	}
}

func TestExportFilesFlags(t *testing.T) {
	f := &fakeFiles{
		files:     map[string][]models.ProjectFile{"space-1": {{Path: "a.txt", Size: 1}}},
		artifacts: []models.Artifact{{ID: "img", Type: "GENERATED_IMAGE", Location: "s3://x"}},
	}
	for name, set := range map[string]func(*ExportCmd){
		"--no-files":                          func(c *ExportCmd) { c.Files = false },
		"--no-spaces + --no-artifacts":        func(c *ExportCmd) { c.Spaces = false; c.Artifacts = false },
		"--no-project-files + --no-artifacts": func(c *ExportCmd) { c.ProjectFiles = false; c.Artifacts = false },
	} {
		cmd := newFileTestCmd(t)
		set(cmd)
		f.downloads = nil
		res, err := cmd.exportFiles(context.Background(), f.source(), []models.Space{{UUID: "space-1"}}, nil, &api.Issues{})
		if err != nil {
			t.Fatal(err)
		}
		if len(f.downloads) != 0 || len(res.artifacts) != 0 {
			t.Errorf("%s: downloads = %v, artifacts = %d", name, f.downloads, len(res.artifacts))
		}
	}
}

// Locations expire: a failed artifact is retried once with the location from
// a fresh listing.
func TestExportFilesRetriesArtifactsWithFreshLocations(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Spaces = false
	f := &fakeFiles{contents: map[string]string{"https://dl.test/fresh": "png"}}
	src := f.source()
	listings := 0
	src.listArtifacts = func(context.Context) ([]models.Artifact, error) {
		listings++
		loc := "expired"
		if listings > 1 {
			loc = "fresh"
		}
		return []models.Artifact{{ID: "img", Type: "GENERATED_IMAGE", Filename: "x.png", Location: loc}}, nil
	}
	src.artifactURL = func(_ context.Context, a models.Artifact) (string, error) {
		if a.Location == "expired" {
			return "", errors.New("HTTP 400")
		}
		return "https://dl.test/" + a.Location, nil
	}
	issues := &api.Issues{}
	res, err := cmd.exportFiles(context.Background(), src, nil, nil, issues)
	if err != nil {
		t.Fatal(err)
	}
	if listings != 2 || len(issues.List()) != 0 || res.artifacts[0].File == "" {
		t.Errorf("listings = %d, failures = %+v, artifact = %+v", listings, issues.List(), res.artifacts[0])
	}
}

// A per-artifact 403 (ErrNotAuthenticated from download-asset) must NOT abort
// the export: the artifact is retried with a fresh location, and if it still
// fails the failure is recorded as an issue while a second, healthy artifact
// is downloaded normally ("the rest proceeds").
func TestExportFilesArtifactAuthFailureDoesNotAbort(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Spaces = false
	f := &fakeFiles{contents: map[string]string{"https://dl.test/good": "ok-content"}}
	src := f.source()
	listings := 0
	src.listArtifacts = func(context.Context) ([]models.Artifact, error) {
		listings++
		return []models.Artifact{
			{ID: "bad", Type: "GENERATED_IMAGE", Filename: "bad.png", Location: "loc"},
			{ID: "good", Type: "GENERATED_IMAGE", Filename: "good.png", Location: "loc"},
		}, nil
	}
	// The download-link endpoint 403s for "bad" on every attempt; "good" resolves.
	src.artifactURL = func(_ context.Context, a models.Artifact) (string, error) {
		if a.ID == "bad" {
			return "", client.ErrNotAuthenticated
		}
		return "https://dl.test/good", nil
	}
	issues := &api.Issues{}
	_, err := cmd.exportFiles(context.Background(), src, nil, nil, issues)
	if err != nil {
		t.Fatalf("exportFiles = %v, want nil (a per-artifact 403 must not abort)", err)
	}
	if listings != 2 {
		t.Errorf("listArtifacts called %d times, want 2 (initial + retry)", listings)
	}
	failures := issues.List()
	if len(failures) != 1 {
		t.Fatalf("issues = %d, want exactly 1 failure", len(failures))
	}
	if failures[0].Item != "bad.png" {
		t.Errorf("failure item = %q, want %q", failures[0].Item, "bad.png")
	}
	// The healthy artifact must have been downloaded.
	downloaded := false
	for _, d := range f.downloads {
		if d == "https://dl.test/good" {
			downloaded = true
		}
	}
	if !downloaded {
		t.Errorf("good artifact was not downloaded; downloads = %v", f.downloads)
	}
}

// A dead session (listArtifacts returning ErrNotAuthenticated on the retry
// re-listing) must still abort the export, even though a per-artifact 403
// does not.
func TestExportFilesArtifactDeadSessionAborts(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Spaces = false
	f := &fakeFiles{}
	src := f.source()
	listings := 0
	src.listArtifacts = func(context.Context) ([]models.Artifact, error) {
		listings++
		if listings > 1 {
			return nil, client.ErrNotAuthenticated
		}
		return []models.Artifact{{ID: "img", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "loc"}}, nil
	}
	src.artifactURL = func(_ context.Context, a models.Artifact) (string, error) {
		return "", client.ErrNotAuthenticated
	}
	issues := &api.Issues{}
	_, err := cmd.exportFiles(context.Background(), src, nil, nil, issues)
	if !errors.Is(err, client.ErrNotAuthenticated) {
		t.Fatalf("exportFiles = %v, want ErrNotAuthenticated (dead session must abort)", err)
	}
	if listings != 2 {
		t.Errorf("listArtifacts called %d times, want 2", listings)
	}
}

func TestExportFilesRejectsSizeMismatch(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Artifacts = false
	f := &fakeFiles{
		files:    map[string][]models.ProjectFile{"space-1": {{Path: "a.txt", Size: 5}}},
		contents: map[string]string{"https://dl.test/space-1/a.txt": "abc"},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "S"}}
	issues := &api.Issues{}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, issues); err != nil {
		t.Fatal(err)
	}
	if spaces[0].Files[0].File != "" || len(issues.List()) != 1 {
		t.Errorf("file = %+v, failures = %+v", spaces[0].Files[0], issues.List())
	}
	if _, err := os.Stat(filepath.Join(cmd.Output, filepath.FromSlash(export.SpaceFileDirs(spaces)[0]), "a.txt")); !os.IsNotExist(err) {
		t.Errorf("mismatched download saved: %v", err)
	}
}

// The API has no hash or modification time, so a file changed upstream at the
// same size looks up to date; --refresh-files downloads everything again.
func TestExportFilesRefreshFilesDownloadsAgain(t *testing.T) {
	cmd := newFileTestCmd(t)
	f := &fakeFiles{
		files:     map[string][]models.ProjectFile{"space-1": {{Path: "a.txt", Size: 3}}},
		artifacts: []models.Artifact{{ID: "img", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "loc"}},
		contents: map[string]string{
			"https://dl.test/space-1/a.txt": "old",
			"https://dl.test/artifact/img":  "png",
		},
	}
	run := func() {
		t.Helper()
		spaces := []models.Space{{UUID: "space-1", Name: "S"}}
		if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
			t.Fatal(err)
		}
	}
	run()
	f.contents["https://dl.test/space-1/a.txt"] = "new"
	f.downloads = nil
	run()
	if len(f.downloads) != 0 {
		t.Fatalf("second run downloaded %v", f.downloads)
	}
	cmd.RefreshFiles = true
	run()
	if len(f.downloads) != 2 {
		t.Fatalf("refresh downloaded %v, want both files", f.downloads)
	}
	got, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(export.SpaceFileDirs([]models.Space{{UUID: "space-1", Name: "S"}})[0]), "a.txt"))
	if err != nil || string(got) != "new" {
		t.Errorf("a.txt = %q, %v", got, err)
	}
}

// A run that overwrites a file and then aborts must not leave the previous
// record vouching for it: the next run would accept the new content by size.
func TestExportFilesInterruptedRunReleasesOverwrittenRecords(t *testing.T) {
	cmd := newFileTestCmd(t)
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	f := &fakeFiles{
		files:     map[string][]models.ProjectFile{"space-1": {{Path: "a?b", Size: 3}}},
		artifacts: []models.Artifact{{ID: "a1", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "loc", CreatedAt: day}},
		contents: map[string]string{
			"https://dl.test/space-1/a?b":   "OLD",
			"https://dl.test/space-1/a:b":   "NEW",
			"https://dl.test/artifact/a1":   "old",
			"https://dl.test/artifact/a2":   "new",
			"https://dl.test/space-1/z.txt": "z",
		},
		urlErr: map[string]error{},
	}
	run := func() ([]models.Space, error) {
		spaces := []models.Space{{UUID: "space-1", Name: "S"}}
		_, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{})
		return spaces, err
	}
	if _, err := run(); err != nil {
		t.Fatal(err)
	}

	// "a:b" sorts first and takes over a_b; then the session expires.
	f.files["space-1"] = []models.ProjectFile{{Path: "a:b", Size: 3}, {Path: "z.txt", Size: 1}}
	f.urlErr["z.txt"] = client.ErrNotAuthenticated
	if _, err := run(); !errors.Is(err, client.ErrNotAuthenticated) {
		t.Fatalf("second run = %v, want auth error", err)
	}

	// Same for artifacts: a2 takes over a1's path, then the run aborts.
	// A per-artifact 403 is no longer fatal (it is retried/skipped), so the
	// interruption is simulated with a cancellation, which must still abort.
	f.files["space-1"] = []models.ProjectFile{{Path: "a?b", Size: 3}}
	f.artifacts = []models.Artifact{
		{ID: "a2", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "loc", CreatedAt: day},
		{ID: "a3", Type: "GENERATED_IMAGE", Filename: "y.png", Location: "loc", CreatedAt: day.Add(time.Hour)},
	}
	delete(f.urlErr, "z.txt")
	f.urlErr["a3"] = context.Canceled
	if _, err := run(); !errors.Is(err, context.Canceled) {
		t.Fatalf("third run = %v, want cancellation error", err)
	}

	f.artifacts = []models.Artifact{{ID: "a1", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "loc", CreatedAt: day}}
	clear(f.urlErr)
	spaces, err := run()
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		spaces[0].Files[0].File:                      "OLD",
		"artifacts/generated_image/2026-03-04-x.png": "old",
	} {
		data, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(rel)))
		if err != nil || string(data) != want {
			t.Errorf("%s = %q, %v; want %q", rel, data, err, want)
		}
	}
}

// A listed size of zero is a real size, not "unknown".
func TestExportFilesChecksZeroListedSize(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Artifacts = false
	f := &fakeFiles{
		files:    map[string][]models.ProjectFile{"space-1": {{Path: "empty.txt", Size: 0}}},
		contents: map[string]string{"https://dl.test/space-1/empty.txt": "abc"},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "S"}}
	issues := &api.Issues{}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, issues); err != nil {
		t.Fatal(err)
	}
	if spaces[0].Files[0].File != "" || len(issues.List()) != 1 {
		t.Errorf("file = %+v, failures = %+v", spaces[0].Files[0], issues.List())
	}
}

// Paths that differ as text can be one file on disk (case-insensitive or
// normalization-insensitive volumes). A hard link stands in for that here,
// since os.SameFile sees both alike on every OS.
func TestExportFilesSeparatesPathsThatAreOneFile(t *testing.T) {
	cmd := newFileTestCmd(t)
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	f := &fakeFiles{
		files:     map[string][]models.ProjectFile{"space-1": {{Path: "A.txt", Size: 3}}},
		artifacts: []models.Artifact{{ID: "a1", Type: "GENERATED_IMAGE", Filename: "x.png", Location: "loc", CreatedAt: day}},
		contents: map[string]string{
			"https://dl.test/space-1/A.txt": "OLD",
			"https://dl.test/space-1/B.txt": "NEW",
			"https://dl.test/artifact/a1":   "old",
			"https://dl.test/artifact/a2":   "new",
		},
	}
	run := func() []models.Space {
		t.Helper()
		spaces := []models.Space{{UUID: "space-1", Name: "S"}}
		issues := &api.Issues{}
		if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, issues); err != nil || len(issues.List()) > 0 {
			t.Fatalf("exportFiles = %v, failures %+v", err, issues.List())
		}
		return spaces
	}
	spaces := run()
	dir := export.SpaceFileDirs(spaces)[0]
	link := func(from, to string) {
		t.Helper()
		if err := os.Link(filepath.Join(cmd.Output, filepath.FromSlash(from)), filepath.Join(cmd.Output, filepath.FromSlash(to))); err != nil {
			t.Skipf("hard links not supported: %v", err)
		}
	}
	link(dir+"/A.txt", dir+"/B.txt")
	link("artifacts/generated_image/2026-03-04-x.png", "artifacts/generated_image/2026-03-04-y.png")

	f.files["space-1"] = []models.ProjectFile{{Path: "A.txt", Size: 3}, {Path: "B.txt", Size: 3}}
	f.artifacts = append(f.artifacts, models.Artifact{ID: "a2", Type: "GENERATED_IMAGE", Filename: "y.png", Location: "loc", CreatedAt: day.Add(time.Hour)})
	f.downloads = nil
	spaces = run()
	if len(f.downloads) != 2 {
		t.Errorf("downloads = %v, want only B.txt and a2", f.downloads)
	}
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	a, b := spaces[0].Files[0].File, spaces[0].Files[1].File
	if a != dir+"/A.txt" || b == dir+"/B.txt" || read(a) != "OLD" || read(b) != "NEW" {
		t.Errorf("files = %q (%q), %q (%q); want B.txt moved aside", a, read(a), b, read(b))
	}
	index, err := export.LoadArtifactIndex(openRoot(t, cmd.Output))
	if err != nil || len(index.Artifacts) != 2 {
		t.Fatalf("artifact index = %+v, %v", index, err)
	}
	a1, a2 := index.Artifacts[0].File, index.Artifacts[1].File
	if a2 == "artifacts/generated_image/2026-03-04-y.png" || read(a1) != "old" || read(a2) != "new" {
		t.Errorf("artifacts = %q (%q), %q (%q); want a2 moved aside", a1, read(a1), a2, read(a2))
	}

	// The placement is stable: the next run finds everything up to date.
	f.downloads = nil
	run()
	if len(f.downloads) != 0 {
		t.Errorf("third run downloaded %v", f.downloads)
	}
}

// A record whose file is the target of a download under another name is
// released before the download, so an interrupted run cannot leave it
// vouching for replaced content.
func TestExportFilesReleasesRecordsForTheSameFile(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Artifacts = false
	f := &fakeFiles{
		files: map[string][]models.ProjectFile{"space-1": {{Path: "x.txt", Size: 3}}},
		contents: map[string]string{
			"https://dl.test/space-1/x.txt": "OLD",
			"https://dl.test/space-1/y.txt": "NEW",
		},
		urlErr: map[string]error{},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "S"}}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
		t.Fatal(err)
	}
	dir := export.SpaceFileDirs(spaces)[0]
	if err := os.Link(filepath.Join(cmd.Output, filepath.FromSlash(dir+"/x.txt")), filepath.Join(cmd.Output, filepath.FromSlash(dir+"/y.txt"))); err != nil {
		t.Skipf("hard links not supported: %v", err)
	}

	f.files["space-1"] = []models.ProjectFile{{Path: "y.txt", Size: 3}, {Path: "z.txt", Size: 1}}
	f.urlErr["y.txt"] = client.ErrNotAuthenticated
	spaces = []models.Space{{UUID: "space-1", Name: "S"}}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); !errors.Is(err, client.ErrNotAuthenticated) {
		t.Fatalf("second run = %v, want auth error", err)
	}
	index, err := export.LoadProjectFileIndex(openRoot(t, cmd.Output), export.ProjectFileIndexPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(index.Files) != 0 {
		t.Errorf("index after aborted run = %+v, want the x.txt record released", index.Files)
	}
}

// A path moved aside never lands on a path another listed file has, also
// when that file is new and nothing exists there yet.
func TestExportFilesNeverPlacesTwoFilesOnOnePath(t *testing.T) {
	setup := func(t *testing.T) (*ExportCmd, *fakeFiles, string) {
		t.Helper()
		cmd := newFileTestCmd(t)
		cmd.Artifacts = false
		f := &fakeFiles{
			files:    map[string][]models.ProjectFile{"space-1": {{Path: "A.txt", Size: 3}}},
			contents: map[string]string{"https://dl.test/space-1/A.txt": "AAA", "https://dl.test/space-1/B.txt": "BBB"},
		}
		spaces := []models.Space{{UUID: "space-1", Name: "S"}}
		if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
			t.Fatal(err)
		}
		dir := export.SpaceFileDirs(spaces)[0]
		if err := os.Link(filepath.Join(cmd.Output, filepath.FromSlash(dir+"/A.txt")), filepath.Join(cmd.Output, filepath.FromSlash(dir+"/B.txt"))); err != nil {
			t.Skipf("hard links not supported: %v", err)
		}
		return cmd, f, dir
	}
	run := func(t *testing.T, cmd *ExportCmd, f *fakeFiles) []models.ProjectFile {
		t.Helper()
		spaces := []models.Space{{UUID: "space-1", Name: "S"}}
		issues := &api.Issues{}
		if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, issues); err != nil || len(issues.List()) > 0 {
			t.Fatalf("exportFiles = %v, failures %+v", err, issues.List())
		}
		return spaces[0].Files
	}

	// Learn where B.txt is moved to when nothing else is in the way.
	cmd, f, dir := setup(t)
	f.files["space-1"] = []models.ProjectFile{{Path: "A.txt", Size: 3}, {Path: "B.txt", Size: 3}}
	moved := strings.TrimPrefix(run(t, cmd, f)[1].File, dir+"/")
	if moved == "B.txt" {
		t.Fatal("B.txt was not moved aside")
	}

	// Now list a file with exactly that name as well.
	cmd, f, dir = setup(t)
	f.contents["https://dl.test/space-1/"+moved] = "LIT"
	f.files["space-1"] = []models.ProjectFile{{Path: "A.txt", Size: 3}, {Path: "B.txt", Size: 3}, {Path: moved, Size: 3}}
	files := run(t, cmd, f)
	seen := map[string]string{}
	for _, file := range files {
		if other, ok := seen[file.File]; ok {
			t.Fatalf("%s and %s share %s", other, file.Path, file.File)
		}
		seen[file.File] = file.Path
		data, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(file.File)))
		if err != nil {
			t.Fatal(err)
		}
		if want := f.contents["https://dl.test/space-1/"+file.Path]; string(data) != want {
			t.Errorf("%s at %s = %q, want %q", file.Path, file.File, data, want)
		}
	}
	if files[2].File != dir+"/"+moved {
		t.Errorf("%s = %s, want its own name", moved, files[2].File)
	}
}

// A folder whose name the file system resolves to an existing file (here a
// Hangul syllable and its decomposed spelling) is moved aside instead of
// failing to create.
func TestExportFilesMovesFoldersThatAreFiles(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Artifacts = false
	const decomposed, composed = "\u1100\u1161", "\uAC00"
	f := &fakeFiles{
		files: map[string][]models.ProjectFile{"space-1": {{Path: decomposed, Size: 3}}},
		contents: map[string]string{
			"https://dl.test/space-1/" + decomposed:          "one",
			"https://dl.test/space-1/" + composed + "/x.txt": "two",
		},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "S"}}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, &api.Issues{}); err != nil {
		t.Fatal(err)
	}
	dir := export.SpaceFileDirs(spaces)[0]
	// Where the file system does not normalize names, stand in with a hard
	// link; where it does, the composed name already is the file.
	err := os.Link(filepath.Join(cmd.Output, filepath.FromSlash(dir+"/"+decomposed)), filepath.Join(cmd.Output, filepath.FromSlash(dir+"/"+composed)))
	if err != nil && !errors.Is(err, fs.ErrExist) {
		t.Skipf("hard links not supported: %v", err)
	}

	f.files["space-1"] = []models.ProjectFile{{Path: decomposed, Size: 3}, {Path: composed + "/x.txt", Size: 3}}
	spaces = []models.Space{{UUID: "space-1", Name: "S"}}
	issues := &api.Issues{}
	if _, err := cmd.exportFiles(context.Background(), f.source(), spaces, nil, issues); err != nil || len(issues.List()) > 0 {
		t.Fatalf("exportFiles = %v, failures %+v", err, issues.List())
	}
	got := spaces[0].Files[1].File
	if !strings.HasPrefix(got, dir+"/"+composed+"-") || !strings.HasSuffix(got, "/x.txt") {
		t.Fatalf("x.txt = %q, want its folder moved aside", got)
	}
	data, err := os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(got)))
	if err != nil || string(data) != "two" {
		t.Errorf("x.txt = %q, %v", data, err)
	}
	data, err = os.ReadFile(filepath.Join(cmd.Output, filepath.FromSlash(dir+"/"+decomposed)))
	if err != nil || string(data) != "one" {
		t.Errorf("file = %q, %v", data, err)
	}
}

// A release whose index write failed stays pending: every later write
// tries to publish it again first, and nothing is written while that fails.
func TestClaimsStayPendingUntilPublished(t *testing.T) {
	root := openRoot(t, t.TempDir())
	if err := root.WriteFile("a.txt", []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	placer := export.NewPlacer(root, "")
	var writes [][]string
	fail := true
	c := &claims[string]{
		records: []string{"a.txt", "b.txt"},
		file:    func(s string) string { return s },
		write: func(records []string) error {
			writes = append(writes, slices.Clone(records))
			if fail {
				return errors.New("disk full")
			}
			return nil
		},
	}
	if err := c.publish(context.Background()); err != nil || len(writes) != 0 {
		t.Fatalf("publish with nothing released = %v, writes %v", err, writes)
	}
	c.release(placer, []string{"a.txt"})
	for range 2 {
		if err := c.publish(context.Background()); err == nil {
			t.Fatal("publish succeeded while the write fails")
		}
	}
	fail = false
	if err := c.publish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.publish(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"b.txt"}, {"b.txt"}, {"b.txt"}}
	if !slices.EqualFunc(writes, want, slices.Equal) {
		t.Errorf("writes = %v, want %v", writes, want)
	}
}
