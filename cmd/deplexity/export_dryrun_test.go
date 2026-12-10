package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"

	"github.com/clappingmonkey/deplexity/internal/api"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

// dryRunTestSource lists like the API and fails the test on any request a
// dry run must not make (thread details are never requested through it, and
// download links and downloads are refused here).
func dryRunTestSource(t *testing.T, threads []models.Thread, spaces []models.Space, f *fakeFiles) dryRunSource {
	t.Helper()
	files := f.source()
	files.projectFileURL = func(context.Context, string, string) (string, error) {
		t.Error("dry run requested a project file link")
		return "", errors.New("refused")
	}
	files.artifactURL = func(context.Context, models.Artifact) (string, error) {
		t.Error("dry run requested an artifact link")
		return "", errors.New("refused")
	}
	files.download = func(context.Context, string, io.Writer, int64) (int64, error) {
		t.Error("dry run downloaded a file")
		return 0, errors.New("refused")
	}
	return dryRunSource{
		listThreads: func(context.Context, func(int)) ([]models.Thread, error) {
			return append([]models.Thread(nil), threads...), nil
		},
		listSpaces: func(context.Context) ([]models.Space, error) {
			return append([]models.Space(nil), spaces...), nil
		},
		files: files,
	}
}

// snapshot records every path under dir with its size, mode and time.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		// A folder's modification time is not compared: NTFS updates the
		// copy kept in the parent's listing lazily, so merely opening a
		// folder the export just wrote into can change it. Added or removed
		// entries show up in the entry count, and files are compared in full.
		if info.IsDir() {
			out[p] = info.Mode().String()
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[p] = fmt.Sprintf("%v %v %d %x", info.Mode(), info.ModTime(), info.Size(), sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func dryRunFixture() ([]models.Thread, []models.Space, *fakeFiles) {
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	threads := []models.Thread{
		{UUID: "t1", Slug: "first", Title: "First thread", ContextUUID: "ctx-1"},
		{UUID: "t2", Slug: "second", Title: "Second thread", ContextUUID: "ctx-2"},
	}
	spaces := []models.Space{{UUID: "space-1", Name: "Research", Slug: "research"}}
	f := &fakeFiles{
		files: map[string][]models.ProjectFile{
			"space-1": {{Path: "docs/Notes.md", Size: 5}, {Path: "big.bin", Size: 2 << 20}},
		},
		artifacts: []models.Artifact{
			{ID: "img", Type: "GENERATED_IMAGE", Filename: "pic.png", ContextUUID: "ctx-1", CreatedAt: day, Location: "s3://x"},
			{ID: "link", Type: "EXTERNAL_URL", URL: "https://example.test"},
		},
		contents: map[string]string{
			"https://dl.test/space-1/docs/Notes.md": "notes",
			"https://dl.test/artifact/img":          "png!",
		},
	}
	return threads, spaces, f
}

func TestDryRunWritesNothingToAMissingFolder(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Output = filepath.Join(t.TempDir(), "out")
	cmd.Threads = true
	cmd.Format = []string{"json", "pdf"}
	threads, spaces, f := dryRunFixture()

	var err error
	out := captureStdout(t, func() {
		err = cmd.dryRun(context.Background(), dryRunTestSource(t, threads, spaces, f))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(cmd.Output); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("output folder was created: %v", snapshot(t, cmd.Output))
	}
	for _, want := range []string{
		"Threads:       2 listed: 2 to fetch (2 new), 0 up to date",
		"First thread (new)",
		"Spaces:        1",
		"Project files: 1 to download (5 B), 0 up to date, 1 over --max-file-size (2.0 MiB)",
		"Research/docs/Notes.md (5 B)",
		"Research/big.bin (2.0 MiB, over --max-file-size, skipped)",
		"Artifacts:     1 to download (sizes are known only after download), 0 up to date, 1 links only",
		"artifacts/generated_image/2026-03-04-pic.png",
		"PDFs:          2 to render, 0 up to date (2 of them after fetching, listed under Threads)",
		"Dry run complete; nothing was written.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestDryRunAfterAnExportChangesNothing(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Threads = true
	cmd.Format = []string{"json"}
	threads, spaces, f := dryRunFixture()

	// A real export of thread t1 and of the files.
	jsonExp := &export.JSONExporter{OutputDir: cmd.Output}
	cached := threads[0]
	cached.Complete = true
	if err := jsonExp.ExportThread(&cached); err != nil {
		t.Fatal(err)
	}
	refs := buildRefsFromThreads(threads)
	refs[0].CacheSlug = "first"
	index := &models.ThreadIndex{Threads: refs, Total: len(refs), Complete: true, FetchedAt: time.Now().UTC()}
	if err := jsonExp.SaveThreadIndex(index); err != nil {
		t.Fatal(err)
	}
	listed := append([]models.Space(nil), spaces...)
	if _, err := cmd.exportFiles(context.Background(), f.source(), listed, threads, &api.Issues{}); err != nil {
		t.Fatal(err)
	}

	before := snapshot(t, cmd.Output)
	var err error
	out := captureStdout(t, func() {
		err = cmd.dryRun(context.Background(), dryRunTestSource(t, threads, spaces, f))
	})
	if err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, cmd.Output)
	if len(before) != len(after) {
		t.Errorf("dry run changed the folder: %d entries before, %d after", len(before), len(after))
	}
	for p, v := range before {
		if after[p] != v {
			t.Errorf("dry run changed %s", p)
		}
	}
	for _, want := range []string{
		"Using cached thread list",
		"Threads:       2 listed: 1 to fetch (1 new), 1 up to date",
		"Project files: 0 to download (0 B), 1 up to date, 1 over --max-file-size",
		"Artifacts:     0 to download (sizes are known only after download), 1 up to date, 1 links only",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestDryRunListingFailureExitsNonZero(t *testing.T) {
	cmd := newFileTestCmd(t)
	threads, spaces, f := dryRunFixture()
	f.listErr = map[string]error{"space-1": errors.New("500")}

	var err error
	out := captureStdout(t, func() {
		err = cmd.dryRun(context.Background(), dryRunTestSource(t, threads, spaces, f))
	})
	if !errors.Is(err, errDryRunIncomplete) {
		t.Fatalf("err = %v, want errDryRunIncomplete", err)
	}
	if entries, _ := os.ReadDir(cmd.Output); len(entries) != 0 {
		t.Errorf("dry run wrote %v", entries)
	}
	if want := "0 to download (0 B), 0 up to date, 1 spaces not listed"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if !strings.Contains(out, "Research (files could not be listed)") {
		t.Errorf("failed space not listed:\n%s", out)
	}
}

func TestDryRunFatalErrorAborts(t *testing.T) {
	cmd := newFileTestCmd(t)
	threads, spaces, f := dryRunFixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src := dryRunTestSource(t, threads, spaces, f)
	src.listSpaces = func(ctx context.Context) ([]models.Space, error) { return nil, ctx.Err() }

	var err error
	captureStdout(t, func() { err = cmd.dryRun(ctx, src) })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestDryRunCanceledAfterListingIsNotComplete(t *testing.T) {
	cmd := newFileTestCmd(t)
	threads, spaces, f := dryRunFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := dryRunTestSource(t, threads, spaces, f)
	listArtifacts := src.files.listArtifacts
	src.files.listArtifacts = func(ctx context.Context) ([]models.Artifact, error) {
		cancel() // Ctrl+C while the last listing succeeds
		return listArtifacts(ctx)
	}

	var err error
	out := captureStdout(t, func() { err = cmd.dryRun(ctx, src) })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if strings.Contains(out, "Dry run complete") {
		t.Errorf("canceled dry run reported completion:\n%s", out)
	}
}

func TestDryRunThreadListFailureIsIncomplete(t *testing.T) {
	cmd := newFileTestCmd(t)
	cmd.Threads = true
	cmd.Refresh = true
	threads, spaces, f := dryRunFixture()
	src := dryRunTestSource(t, threads, spaces, f)
	src.listThreads = func(context.Context, func(int)) ([]models.Thread, error) {
		return nil, errors.New("502")
	}

	var err error
	captureStdout(t, func() { err = cmd.dryRun(context.Background(), src) })
	if !errors.Is(err, errDryRunIncomplete) {
		t.Fatalf("err = %v, want errDryRunIncomplete", err)
	}
	if entries, _ := os.ReadDir(cmd.Output); len(entries) != 0 {
		t.Errorf("dry run wrote %v", entries)
	}
}

func TestDryRunListsSpaces(t *testing.T) {
	cmd := newFileTestCmd(t)
	threads, spaces, f := dryRunFixture()
	out := captureStdout(t, func() {
		if err := cmd.dryRun(context.Background(), dryRunTestSource(t, threads, spaces, f)); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "      Research\n") {
		t.Errorf("space names not listed:\n%s", out)
	}
}

func TestDryRunPDFsLeaveUpdatedThreadsOpen(t *testing.T) {
	cmd := newFileTestCmd(t)
	cases := []struct {
		force bool
		want  string
	}{
		{false, "1 to render, 0 up to date (1 of them after fetching, listed under Threads), 2 decided after fetching (rendered only if the content changed)"},
		{true, "3 to render, 0 up to date (3 of them after fetching, listed under Threads)"},
	}
	for _, tc := range cases {
		cmd.ForcePDF = tc.force
		c, err := cmd.dryRunPDFs(context.Background(), nil, 1, 2)
		if err != nil {
			t.Fatal(err)
		}
		if c.summary != tc.want {
			t.Errorf("force=%v: summary = %q, want %q", tc.force, c.summary, tc.want)
		}
	}
}

func TestDryRunPDFsCountUpToDateCachedThreads(t *testing.T) {
	cmd := newFileTestCmd(t)
	threads, _, _ := dryRunFixture()
	fresh, stale := threads[0], threads[1]
	exp := export.NewPDFExporter(cmd.Output)
	for _, th := range []*models.Thread{&fresh, &stale} {
		if err := os.MkdirAll(filepath.Dir(exp.ThreadPDFPath(th)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exp.ThreadPDFPath(th), []byte("pdf"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fingerprint, err := export.ThreadPDFFingerprint(&fresh)
	if err != nil {
		t.Fatal(err)
	}
	if err := exp.WritePDFFingerprint(&fresh, fingerprint); err != nil {
		t.Fatal(err)
	}

	c, err := cmd.dryRunPDFs(context.Background(), []models.Thread{fresh, stale}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := "1 to render, 1 up to date"; c.summary != want {
		t.Errorf("summary = %q, want %q", c.summary, want)
	}
	if len(c.items) != 1 || c.items[0] != "Second thread" {
		t.Errorf("items = %q, want [Second thread]", c.items)
	}
}

func TestDryRunItemsAreCappedWithoutVerbose(t *testing.T) {
	items := make([]string, dryRunListLimit+5)
	for i := range items {
		items[i] = "item"
	}
	cmd := &ExportCmd{}
	out := captureStdout(t, func() { cmd.printDryRunItems(items) })
	if got := strings.Count(out, "item"); got != dryRunListLimit {
		t.Errorf("listed %d items, want %d", got, dryRunListLimit)
	}
	if !strings.Contains(out, "... and 5 more (use -v to list all)") {
		t.Errorf("output = %q", out)
	}
	cmd.verbose = true
	out = captureStdout(t, func() { cmd.printDryRunItems(items) })
	if got := strings.Count(out, "item"); got != len(items) {
		t.Errorf("verbose listed %d items, want %d", got, len(items))
	}
}

func TestDryRunFlagParses(t *testing.T) {
	for _, args := range [][]string{{"export", "-n"}, {"export", "--dry-run"}} {
		var cli CLI
		parser, err := kong.New(&cli)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parser.Parse(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !cli.Export.DryRun {
			t.Errorf("%v: DryRun not set", args)
		}
	}
}

func TestThreadLabel(t *testing.T) {
	long := strings.Repeat("a", maxLabelRunes+10)
	for _, tc := range []struct{ title, want string }{
		{"", "uuid-1"},
		{"  \n ", "uuid-1"},
		{"first line\n\nsecond\tline", "first line second line"},
		{long, strings.Repeat("a", maxLabelRunes-1) + "…"},
	} {
		if got := threadLabel(tc.title, "uuid-1"); got != tc.want {
			t.Errorf("threadLabel(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}
