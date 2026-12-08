package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

func TestRequestDelayValidation(t *testing.T) {
	tests := []struct {
		name string
		ms   int
		want time.Duration
		err  string
	}{
		{name: "zero", ms: 0},
		{name: "positive", ms: 500, want: 500 * time.Millisecond},
		{name: "negative", ms: -1, err: "--delay must be non-negative"},
	}
	maxInt := int(^uint(0) >> 1)
	maxMilliseconds := int64((time.Duration(1<<63 - 1)) / time.Millisecond)
	if int64(maxInt) > maxMilliseconds {
		tests = append(tests, struct {
			name string
			ms   int
			want time.Duration
			err  string
		}{name: "overflow", ms: int(maxMilliseconds + 1), err: "--delay is too large"})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := requestDelay(tt.ms)
			if tt.err != "" {
				if err == nil || err.Error() != tt.err {
					t.Fatalf("requestDelay(%d) error = %v, want %q", tt.ms, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("requestDelay(%d): %v", tt.ms, err)
			}
			if got != tt.want {
				t.Errorf("requestDelay(%d) = %v, want %v", tt.ms, got, tt.want)
			}
		})
	}
}

func TestExportRejectsNegativeDelayBeforeSessionLoad(t *testing.T) {
	cmd := &ExportCmd{Delay: -1}
	if err := cmd.Run(context.Background()); err == nil || err.Error() != "--delay must be non-negative" {
		t.Fatalf("Run error = %v, want negative delay validation", err)
	}
}

func TestExportRejectsNegativePDFTimeoutBeforeSessionLoad(t *testing.T) {
	cmd := &ExportCmd{PDFTimeout: -time.Second}
	err := cmd.Run(context.Background())
	if err == nil || err.Error() != "--pdf-timeout must be non-negative" {
		t.Fatalf("Run error = %v, want negative timeout validation", err)
	}
}

func TestPDFTimeoutDefault(t *testing.T) {
	var cli CLI
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"export"}); err != nil {
		t.Fatal(err)
	}
	if cli.Export.PDFTimeout != 30*time.Minute {
		t.Fatalf("PDFTimeout = %v, want 30m", cli.Export.PDFTimeout)
	}
}

func TestFileFlagsParse(t *testing.T) {
	for _, env := range []string{"DEPLEXITY_MAX_FILE_SIZE", "DEPLEXITY_FILES", "DEPLEXITY_PROJECT_FILES", "DEPLEXITY_ARTIFACTS"} {
		t.Setenv(env, "")
		_ = os.Unsetenv(env)
	}
	for args, want := range map[string]int64{"": 1 << 30, "--max-file-size 200MB": 200e6, "--max-file-size 0": 0} {
		var cli CLI
		parser, err := kong.New(&cli)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parser.Parse(append([]string{"export"}, strings.Fields(args)...)); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if int64(cli.Export.MaxFileSize) != want || !cli.Export.wantArtifacts() {
			t.Errorf("%q: MaxFileSize = %d, want %d", args, cli.Export.MaxFileSize, want)
		}
	}
	var cli CLI
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"export", "--no-files"}); err != nil {
		t.Fatal(err)
	}
	if cli.Export.wantArtifacts() || cli.Export.wantProjectFiles() {
		t.Error("--no-files left downloads on")
	}
	if _, err := parser.Parse([]string{"export", "--max-file-size", "lots"}); err == nil {
		t.Error("invalid --max-file-size accepted")
	}
}

func TestExportHelpExplainsIncrementalPDF(t *testing.T) {
	var cli CLI
	var out bytes.Buffer
	parser, err := kong.New(&cli, kong.Name("deplexity"), kong.Writers(&out, &out), kong.Exit(func(int) {}))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = parser.Parse([]string{"export", "--help"})
	// Kong wraps help text, so compare with whitespace collapsed.
	help := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"--force-pdf", "PDF export is incremental", ".thread.pdf.fingerprint", "--refresh re-fetches thread data"} {
		if !strings.Contains(help, want) {
			t.Errorf("export --help does not mention %q:\n%s", want, help)
		}
	}
}

func TestBuildManifestReportsThreadCompleteness(t *testing.T) {
	threads := []models.Thread{
		{
			UUID:       "thread-1",
			Slug:       "first",
			Bookmarked: true,
			Complete:   true,
			Entries:    []models.Entry{{Sources: []models.Source{{URL: "https://example.com"}}}},
		},
		{UUID: "thread-2", Slug: "second", Complete: true},
	}
	failures := []models.ThreadExportFailure{{UUID: "thread-3", Stage: models.ThreadExportStageFetch, Error: "failed"}}
	account := &models.Account{GlobalSkills: []models.Skill{{ID: "skill-1"}}}

	refs := []models.ThreadRef{{UUID: "thread-1", Slug: "first"}, {UUID: "thread-2", Slug: "second"}, {UUID: "thread-3", Slug: "failed-slug"}}
	manifest := buildManifest([]string{"json"}, threads, refs, []models.Space{{UUID: "space-1"}}, account, failures, nil)
	if manifest.ThreadsComplete {
		t.Fatal("ThreadsComplete = true, want false")
	}
	if manifest.ExpectedThreads != 3 || manifest.Counts.Threads != 2 {
		t.Errorf("expected=%d exported=%d, want 3 and 2", manifest.ExpectedThreads, manifest.Counts.Threads)
	}
	if manifest.Counts.Spaces != 1 || manifest.Counts.Sources != 1 || manifest.Counts.Bookmarks != 1 || manifest.Counts.GlobalSkills != 1 {
		t.Errorf("counts = %#v, want one space, source, bookmark, and global skill", manifest.Counts)
	}
	if len(manifest.FailedThreads) != 1 || manifest.FailedThreads[0].UUID != "thread-3" {
		t.Errorf("FailedThreads = %#v, want thread-3", manifest.FailedThreads)
	}
	if manifest.ThreadIndex["thread-1"] != "first" {
		t.Errorf("ThreadIndex = %#v, want exported thread", manifest.ThreadIndex)
	}
	if manifest.ThreadIndex["thread-3"] != "failed-slug" {
		t.Errorf("ThreadIndex = %#v, want failed thread list slug preserved", manifest.ThreadIndex)
	}

	complete := buildManifest([]string{"json"}, nil, nil, nil, nil, nil, nil)
	if !complete.ThreadsComplete || complete.ExpectedThreads != 0 {
		t.Errorf("no-thread manifest = %#v, want complete with zero expected threads", complete)
	}
}

func TestFinalizeExportWritesPartialManifestBeforeReturningError(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	manifest := &models.ExportManifest{
		ThreadsComplete: false,
		ExpectedThreads: 2,
		FailedThreads: []models.ThreadExportFailure{{
			UUID:  "thread-2",
			Stage: models.ThreadExportStageFetch,
			Error: "failed",
		}},
	}

	err := finalizeExport(context.Background(), jsonExp, manifest)
	if !errors.Is(err, errIncompleteThreadExport) {
		t.Fatalf("error = %v, want errIncompleteThreadExport", err)
	}
	raw, readErr := os.ReadFile(filepath.Join(jsonExp.OutputDir, "manifest.json"))
	if readErr != nil {
		t.Fatalf("manifest was not written before error: %v", readErr)
	}
	if !strings.Contains(string(raw), `"threads_complete": false`) || !strings.Contains(string(raw), `"uuid": "thread-2"`) {
		t.Fatalf("manifest = %s, want partial status and failed thread", raw)
	}
}

func TestFinalizeExport(t *testing.T) {
	t.Run("canceled writes no manifest", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "out")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := finalizeExport(ctx, &export.JSONExporter{OutputDir: dir}, buildManifest(nil, nil, nil, nil, nil, nil, nil))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(err) {
			t.Fatalf("manifest written for a canceled run: %v", err)
		}
	})
	t.Run("creates the output dir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "fresh", "out")
		if err := finalizeExport(context.Background(), &export.JSONExporter{OutputDir: dir}, buildManifest(nil, nil, nil, nil, nil, nil, nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("section failures exit non-zero", func(t *testing.T) {
		dir := t.TempDir()
		sections := []models.SectionFailure{{Section: models.SectionSpaceDetail, Item: "space", Error: "boom"}}
		err := finalizeExport(context.Background(), &export.JSONExporter{OutputDir: dir}, buildManifest(nil, nil, nil, nil, nil, nil, sections))
		if !errors.Is(err, errIncompleteSections) || errors.Is(err, errIncompleteThreadExport) {
			t.Fatalf("err = %v, want only errIncompleteSections", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m models.ExportManifest
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		if m.SectionsComplete || len(m.FailedSections) != 1 {
			t.Fatalf("manifest sections = %v %+v", m.SectionsComplete, m.FailedSections)
		}
	})
}
