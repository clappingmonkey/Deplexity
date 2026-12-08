package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
)

func TestNeedsThreadFetch(t *testing.T) {
	previous := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	current := previous.Add(time.Hour)
	cached := &models.Thread{Complete: true}

	tests := []struct {
		name    string
		refresh bool
		ref     models.ThreadRef
		cached  *models.Thread
		err     error
		want    bool
	}{
		{name: "missing cached detail", err: errors.New("not found"), want: true},
		{name: "unchanged without refresh", ref: models.ThreadRef{UpdatedAt: current, FetchedUpdatedAt: previous}, cached: cached, want: false},
		{name: "unchanged with refresh", refresh: true, ref: models.ThreadRef{UpdatedAt: previous, FetchedUpdatedAt: previous}, cached: cached, want: false},
		{name: "newer with refresh", refresh: true, ref: models.ThreadRef{UpdatedAt: current, FetchedUpdatedAt: previous}, cached: cached, want: true},
		{name: "unknown current timestamp", refresh: true, ref: models.ThreadRef{FetchedUpdatedAt: previous}, cached: cached, want: true},
		{name: "no fetched watermark", refresh: true, ref: models.ThreadRef{UpdatedAt: current}, cached: cached, want: true},
		{name: "nil cached thread", refresh: true, ref: models.ThreadRef{UpdatedAt: current, FetchedUpdatedAt: previous}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := needsThreadFetch(tt.refresh, tt.ref, tt.cached, tt.err); got != tt.want {
				t.Errorf("needsThreadFetch() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestResumePoint(t *testing.T) {
	listed := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	newer := listed.Add(time.Hour)
	partial := &models.Thread{NextCursor: "c1", ListedUpdatedAt: listed}
	ref := models.ThreadRef{UpdatedAt: listed}

	tests := []struct {
		name    string
		refresh bool
		partial *models.Thread
		ref     models.ThreadRef
		want    bool
	}{
		{name: "interrupted fetch", partial: partial, ref: ref, want: true},
		{name: "same instant in another zone", partial: partial, ref: models.ThreadRef{UpdatedAt: listed.In(time.FixedZone("x", 3600))}, want: true},
		{name: "refresh discards checkpoint", refresh: true, partial: partial, ref: ref},
		{name: "no partial on disk", ref: ref},
		{name: "already complete", partial: &models.Thread{Complete: true, NextCursor: "c1", ListedUpdatedAt: listed}, ref: ref},
		{name: "no progress recorded", partial: &models.Thread{ListedUpdatedAt: listed}, ref: ref},
		{name: "thread changed since checkpoint", partial: partial, ref: models.ThreadRef{UpdatedAt: newer}},
		{name: "checkpoint without listing time", partial: &models.Thread{NextCursor: "c1"}, ref: ref},
		{name: "listing without timestamp", partial: partial},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resumePoint(tt.refresh, tt.partial, tt.ref)
			if (got != nil) != tt.want {
				t.Errorf("resumePoint() = %v, want non-nil %t", got, tt.want)
			}
		})
	}
}

func TestIndexServableFromCache(t *testing.T) {
	fresh := time.Now().UTC()
	stale := fresh.Add(-25 * time.Hour)

	tests := []struct {
		name  string
		index *models.ThreadIndex
		want  bool
	}{
		{name: "nil index", index: nil, want: false},
		{name: "complete with threads", index: &models.ThreadIndex{Complete: true, Total: 3, FetchedAt: fresh}, want: true},
		{name: "poisoned empty complete index", index: &models.ThreadIndex{Complete: true, Total: 0, FetchedAt: fresh}, want: false},
		{name: "incomplete index", index: &models.ThreadIndex{Complete: false, Total: 3, FetchedAt: fresh}, want: false},
		{name: "expired cache", index: &models.ThreadIndex{Complete: true, Total: 3, FetchedAt: stale}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := indexServableFromCache(tt.index); got != tt.want {
				t.Errorf("indexServableFromCache() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestFinalizeIndex(t *testing.T) {
	tests := []struct {
		name         string
		total        int
		wantComplete bool
	}{
		{name: "empty result stays incomplete", total: 0, wantComplete: false},
		{name: "populated result is complete", total: 3, wantComplete: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
			index := &models.ThreadIndex{Total: tt.total}

			if err := finalizeIndex(jsonExp, index); err != nil {
				t.Fatalf("finalizeIndex: %v", err)
			}
			if index.Complete != tt.wantComplete {
				t.Errorf("Complete = %t, want %t", index.Complete, tt.wantComplete)
			}
			if index.FetchedAt.IsZero() {
				t.Error("FetchedAt not stamped")
			}

			// The persisted index must round-trip the same completion state, so
			// an empty result cannot be served from cache on the next run.
			reloaded, err := jsonExp.LoadThreadIndex()
			if err != nil {
				t.Fatalf("LoadThreadIndex: %v", err)
			}
			if reloaded == nil {
				t.Fatal("index was not persisted")
			}
			if reloaded.Complete != tt.wantComplete {
				t.Errorf("persisted Complete = %t, want %t", reloaded.Complete, tt.wantComplete)
			}
		})
	}
}

func TestFetchThreadIndexReListsIncompleteCacheFromStart(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	previousUpdatedAt := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	previous := &models.ThreadIndex{
		Threads: []models.ThreadRef{
			{UUID: "old-1", Slug: "previous-old-slug", UpdatedAt: previousUpdatedAt, RetryRequired: true},
			{UUID: "stale"},
		},
		Total:    2,
		Complete: false,
	}
	if err := jsonExp.SaveThreadIndex(previous); err != nil {
		t.Fatalf("SaveThreadIndex: %v", err)
	}

	called := false
	list := func(_ context.Context, onProgress func(int)) ([]models.Thread, error) {
		called = true
		if onProgress != nil {
			onProgress(3)
		}
		return []models.Thread{
			{UUID: "promoted", Slug: "promoted-slug", Title: "Promoted"},
			{UUID: "old-1", Slug: "fresh-old-slug", Title: "Old"},
			{UUID: "tail", Slug: "tail-slug", Title: "Tail"},
		}, nil
	}

	cmd := &ExportCmd{}
	refs, err := cmd.fetchThreadIndex(context.Background(), jsonExp, list)
	if err != nil {
		t.Fatalf("fetchThreadIndex: %v", err)
	}
	if !called {
		t.Fatal("incomplete cache was served without re-listing")
	}
	wantOrder := []string{"promoted", "old-1", "tail"}
	if got := threadRefUUIDs(refs); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("refs = %v, want %v", got, wantOrder)
	}
	if !refs[1].RetryRequired || !refs[1].PreviousUpdatedAt.Equal(previousUpdatedAt) || refs[1].PreviousSlug != "previous-old-slug" {
		t.Fatalf("old-1 metadata = %#v, want retry and previous timestamp preserved", refs[1])
	}
	reloaded, err := jsonExp.LoadThreadIndex()
	if err != nil {
		t.Fatalf("LoadThreadIndex: %v", err)
	}
	if !reloaded.Complete || reloaded.Total != 3 {
		t.Fatalf("persisted index = %#v, want complete total 3", reloaded)
	}
	if got := threadRefUUIDs(reloaded.Threads); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("persisted order = %v, want %v", got, wantOrder)
	}
	if refs[1].Slug != "fresh-old-slug" || reloaded.Threads[1].Slug != "fresh-old-slug" {
		t.Fatalf("fresh slug was not persisted: refs=%#v index=%#v", refs[1], reloaded.Threads[1])
	}
}

func TestFetchThreadIndexServesCompleteCacheWithoutListing(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	index := &models.ThreadIndex{
		Threads:   []models.ThreadRef{{UUID: "cached", Slug: "cached-slug"}},
		Total:     1,
		FetchedAt: time.Now().UTC(),
		Complete:  true,
	}
	if err := jsonExp.SaveThreadIndex(index); err != nil {
		t.Fatalf("SaveThreadIndex: %v", err)
	}
	list := func(context.Context, func(int)) ([]models.Thread, error) {
		t.Fatal("list called for servable complete cache")
		return nil, nil
	}

	cmd := &ExportCmd{}
	refs, err := cmd.fetchThreadIndex(context.Background(), jsonExp, list)
	if err != nil {
		t.Fatalf("fetchThreadIndex: %v", err)
	}
	if got := threadRefUUIDs(refs); !reflect.DeepEqual(got, []string{"cached"}) {
		t.Fatalf("refs = %v, want cached", got)
	}
	if refs[0].Slug != "cached-slug" {
		t.Errorf("cached slug = %q, want cached-slug", refs[0].Slug)
	}
}

// An index from before artifact export has no context UUIDs, so artifacts
// could not be linked to threads. With artifacts on it is listed again once;
// the new listing carries them and is then served from cache.
func TestFetchThreadIndexRelistsIndexWithoutContextUUIDs(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	if err := jsonExp.SaveThreadIndex(&models.ThreadIndex{
		Threads:   []models.ThreadRef{{UUID: "t1", Slug: "s"}},
		Total:     1,
		FetchedAt: time.Now().UTC(),
		Complete:  true,
	}); err != nil {
		t.Fatal(err)
	}
	lists := 0
	list := func(context.Context, func(int)) ([]models.Thread, error) {
		lists++
		return []models.Thread{{UUID: "t1", Slug: "s", ContextUUID: "ctx-1"}}, nil
	}

	noArtifacts := &ExportCmd{Files: true, Artifacts: false}
	if _, err := noArtifacts.fetchThreadIndex(context.Background(), jsonExp, list); err != nil || lists != 0 {
		t.Fatalf("without artifacts: lists = %d, err = %v", lists, err)
	}

	cmd := &ExportCmd{Files: true, Artifacts: true}
	refs, err := cmd.fetchThreadIndex(context.Background(), jsonExp, list)
	if err != nil || lists != 1 || refs[0].ContextUUID != "ctx-1" {
		t.Fatalf("lists = %d, refs = %+v, err = %v", lists, refs, err)
	}
	if _, err := cmd.fetchThreadIndex(context.Background(), jsonExp, list); err != nil || lists != 1 {
		t.Fatalf("relisted again: lists = %d, err = %v", lists, err)
	}
}

func TestFetchThreadIndexRefreshBypassesCompleteCacheAndDemotesOnError(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	index := &models.ThreadIndex{
		Threads:   []models.ThreadRef{{UUID: "cached", RetryRequired: true}},
		Total:     1,
		FetchedAt: time.Now().UTC(),
		Complete:  true,
	}
	if err := jsonExp.SaveThreadIndex(index); err != nil {
		t.Fatalf("SaveThreadIndex: %v", err)
	}
	wantErr := errors.New("refresh interrupted")
	called := false
	list := func(context.Context, func(int)) ([]models.Thread, error) {
		called = true
		return []models.Thread{{UUID: "new-head"}}, wantErr
	}

	cmd := &ExportCmd{Refresh: true}
	if _, err := cmd.fetchThreadIndex(context.Background(), jsonExp, list); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want refresh interruption", err)
	}
	if !called {
		t.Fatal("refresh served complete cache without listing")
	}
	reloaded, err := jsonExp.LoadThreadIndex()
	if err != nil {
		t.Fatalf("LoadThreadIndex: %v", err)
	}
	if reloaded.Complete {
		t.Fatal("failed refresh left the previous index complete")
	}
	if got := threadRefUUIDs(reloaded.Threads); !reflect.DeepEqual(got, []string{"new-head", "cached"}) {
		t.Fatalf("persisted refs = %v, want new prefix and prior cache", got)
	}
	if !reloaded.Threads[1].RetryRequired {
		t.Fatal("prior retry metadata was lost during failed refresh")
	}
}

func TestFetchThreadIndexInterruptedRelistRetainsPriorMetadata(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	previous := &models.ThreadIndex{
		Threads: []models.ThreadRef{
			{UUID: "old-head"},
			{UUID: "deep-retry", Slug: "deep-slug", RetryRequired: true},
		},
		Total:    2,
		Complete: false,
	}
	if err := jsonExp.SaveThreadIndex(previous); err != nil {
		t.Fatalf("SaveThreadIndex: %v", err)
	}
	listErr := errors.New("listing interrupted")
	list := func(context.Context, func(int)) ([]models.Thread, error) {
		return []models.Thread{{UUID: "new-head"}, {UUID: "old-head"}}, listErr
	}

	cmd := &ExportCmd{}
	if _, err := cmd.fetchThreadIndex(context.Background(), jsonExp, list); !errors.Is(err, listErr) {
		t.Fatalf("error = %v, want listing interruption", err)
	}
	reloaded, err := jsonExp.LoadThreadIndex()
	if err != nil {
		t.Fatalf("LoadThreadIndex: %v", err)
	}
	if reloaded.Complete {
		t.Fatal("interrupted re-list was marked complete")
	}
	wantOrder := []string{"new-head", "old-head", "deep-retry"}
	if got := threadRefUUIDs(reloaded.Threads); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("persisted order = %v, want %v", got, wantOrder)
	}
	if !reloaded.Threads[2].RetryRequired {
		t.Fatal("unseen prior retry metadata was lost")
	}
	if reloaded.Threads[2].Slug != "deep-slug" {
		t.Errorf("unseen prior slug = %q, want deep-slug", reloaded.Threads[2].Slug)
	}
}

func threadRefUUIDs(refs []models.ThreadRef) []string {
	uuids := make([]string, len(refs))
	for i := range refs {
		uuids[i] = refs[i].UUID
	}
	return uuids
}

func TestFetchThreadDetailsTracksFailuresAndKeepsSuccessfulThreads(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	refs := []models.ThreadRef{
		{UUID: "thread-1", Title: "First"},
		{UUID: "thread-2", Title: "Second"},
		{UUID: "thread-3", Title: "Third"},
	}
	fetch := func(_ context.Context, uuid string, _ *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		if uuid == "thread-2" {
			return nil, errors.New("upstream failure")
		}
		return &models.Thread{UUID: uuid, Slug: uuid, Complete: true}, nil
	}

	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(threads) != 2 || threads[0].UUID != "thread-1" || threads[1].UUID != "thread-3" {
		t.Fatalf("threads = %#v, want successful threads in reference order", threads)
	}
	if len(failures) != 1 {
		t.Fatalf("failures = %#v, want one failure", failures)
	}
	if failures[0].UUID != "thread-2" || failures[0].Title != "Second" || failures[0].Stage != models.ThreadExportStageFetch {
		t.Errorf("failure = %#v, want thread-2 fetch failure", failures[0])
	}
}

func TestFetchThreadDetailsPreservesSlugThroughCheckpointAndManifest(t *testing.T) {
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	ref := models.ThreadRef{UUID: "thread-1", Slug: "human-readable-slug", Title: "List title", SpaceUUID: "space-1"}
	fetch := func(_ context.Context, uuid string, _ *models.Thread, onPage func(*models.Thread) error) (*models.Thread, error) {
		checkpoint := &models.Thread{UUID: uuid, Slug: uuid, NextCursor: "next"}
		if err := onPage(checkpoint); err != nil {
			return nil, err
		}
		return &models.Thread{UUID: uuid, Slug: uuid, Complete: true}, nil
	}

	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, []models.ThreadRef{ref}, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(failures) != 0 || len(threads) != 1 {
		t.Fatalf("threads=%#v failures=%#v", threads, failures)
	}
	got := threads[0]
	if got.Slug != ref.Slug || got.SpaceUUID != ref.SpaceUUID || got.Title != ref.Title {
		t.Errorf("thread metadata = %#v, want list metadata", got)
	}
	loaded, err := jsonExp.LoadCompleteThread(ref)
	if err != nil {
		t.Fatalf("LoadCompleteThread: %v", err)
	}
	if loaded.Slug != ref.Slug {
		t.Errorf("cached slug = %q, want %q", loaded.Slug, ref.Slug)
	}
	manifest := buildManifest([]string{"json"}, threads, []models.ThreadRef{ref}, nil, nil, nil, nil)
	if manifest.ThreadIndex[ref.UUID] != ref.Slug {
		t.Errorf("manifest index = %#v, want original list slug", manifest.ThreadIndex)
	}
}

func TestFetchThreadDetailsRefetchesLegacyCachesFromStart(t *testing.T) {
	tests := []struct {
		name     string
		complete bool
		cursor   string
	}{
		{name: "complete cache", complete: true},
		{name: "partial checkpoint", cursor: "legacy-cursor"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			legacyDir := filepath.Join(dir, "threads", "thread-1")
			if err := os.MkdirAll(legacyDir, 0755); err != nil {
				t.Fatalf("create legacy directory: %v", err)
			}
			legacy := models.Thread{UUID: "thread-1", Slug: "thread-1", Complete: tt.complete, NextCursor: tt.cursor}
			data, err := json.Marshal(legacy)
			if err != nil {
				t.Fatalf("marshal legacy cache: %v", err)
			}
			if err := os.WriteFile(filepath.Join(legacyDir, "thread.json"), data, 0600); err != nil {
				t.Fatalf("write legacy cache: %v", err)
			}
			jsonExp := &export.JSONExporter{OutputDir: dir}
			ref := models.ThreadRef{UUID: "thread-1", Slug: "human-readable-slug"}
			var called bool
			fetch := func(_ context.Context, uuid string, resume *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
				called = true
				if resume != nil {
					t.Fatalf("resume = %#v, want legacy cache fetched from page one", resume)
				}
				return &models.Thread{UUID: uuid, Slug: uuid, Bookmarked: true, Complete: true}, nil
			}

			cmd := &ExportCmd{}
			threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, []models.ThreadRef{ref}, fetch)
			if err != nil {
				t.Fatalf("fetchThreadDetails: %v", err)
			}
			if !called {
				t.Fatal("fetch was not called for legacy cache")
			}
			if len(failures) != 0 || len(threads) != 1 || threads[0].Slug != ref.Slug || !threads[0].Bookmarked {
				t.Fatalf("threads=%#v failures=%#v", threads, failures)
			}
			if !jsonExp.HasCanonicalThread(ref) {
				t.Fatal("legacy cache was not written to the canonical path")
			}
			if _, err := os.Stat(filepath.Join(legacyDir, "thread.json")); err != nil {
				t.Errorf("legacy cache was removed: %v", err)
			}
		})
	}
}

func TestFetchThreadDetailsRehomesCacheAfterSlugChange(t *testing.T) {
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	old := &models.Thread{UUID: "thread-1", Slug: "old-slug", Complete: true}
	if err := jsonExp.ExportThread(old); err != nil {
		t.Fatalf("seed old canonical cache: %v", err)
	}
	ref := models.ThreadRef{UUID: "thread-1", Slug: "new-slug", PreviousSlug: "old-slug"}
	fetch := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		t.Fatal("fetch called for complete previous-slug cache")
		return nil, nil
	}

	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, []models.ThreadRef{ref}, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(failures) != 0 || len(threads) != 1 || threads[0].Slug != ref.Slug {
		t.Fatalf("threads=%#v failures=%#v", threads, failures)
	}
	if !jsonExp.HasCanonicalThread(ref) {
		t.Fatal("previous-slug cache was not written to the current canonical path")
	}
}

func TestFetchThreadDetailsTracksFinalWriteFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "threads"), []byte("not a directory"), 0600); err != nil {
		t.Fatalf("create blocking file: %v", err)
	}
	jsonExp := &export.JSONExporter{OutputDir: dir}
	refs := []models.ThreadRef{{UUID: "thread-1", Title: "First"}}
	fetch := func(_ context.Context, uuid string, _ *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		return &models.Thread{UUID: uuid, Slug: uuid, Complete: true}, nil
	}

	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(threads) != 0 {
		t.Fatalf("got %d successful threads, want none", len(threads))
	}
	if len(failures) != 1 || failures[0].UUID != "thread-1" || failures[0].Stage != models.ThreadExportStageWrite {
		t.Fatalf("failures = %#v, want thread-1 write failure", failures)
	}
}

func TestFetchThreadDetailsTracksCheckpointFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "threads"), []byte("not a directory"), 0600); err != nil {
		t.Fatalf("create blocking file: %v", err)
	}
	jsonExp := &export.JSONExporter{OutputDir: dir}
	refs := []models.ThreadRef{{UUID: "thread-1", Title: "First"}}
	fetch := func(_ context.Context, uuid string, _ *models.Thread, onPage func(*models.Thread) error) (*models.Thread, error) {
		partial := &models.Thread{UUID: uuid, Slug: uuid, NextCursor: "next"}
		if err := onPage(partial); err != nil {
			return nil, fmt.Errorf("checkpoint failed: %w", err)
		}
		return nil, errors.New("checkpoint unexpectedly succeeded")
	}

	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(threads) != 0 {
		t.Fatalf("got %d successful threads, want none", len(threads))
	}
	if len(failures) != 1 || failures[0].UUID != "thread-1" || failures[0].Stage != models.ThreadExportStageWrite {
		t.Fatalf("failures = %#v, want a write failure recorded for thread-1", failures)
	}
}

func TestFetchThreadDetailsFailedRefreshDoesNotUseStaleCache(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	oldUpdatedAt := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	stale := &models.Thread{UUID: "thread-1", Slug: "thread-1", UpdatedAt: oldUpdatedAt, Complete: true}
	if err := jsonExp.ExportThread(stale); err != nil {
		t.Fatalf("seed stale thread: %v", err)
	}
	refs := []models.ThreadRef{{
		UUID:             "thread-1",
		Title:            "First",
		UpdatedAt:        oldUpdatedAt.Add(time.Hour),
		FetchedUpdatedAt: oldUpdatedAt,
	}}
	fetch := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		return nil, errors.New("refresh failed")
	}

	cmd := &ExportCmd{Refresh: true}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(threads) != 0 {
		t.Fatalf("stale cached thread counted as successful: %#v", threads)
	}
	if len(failures) != 1 || failures[0].UUID != "thread-1" {
		t.Fatalf("failures = %#v, want failed refresh", failures)
	}
}

func TestFetchThreadDetailsReportsStaleSourcesCleanupFailure(t *testing.T) {
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	oldUpdatedAt := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	stale := &models.Thread{
		UUID:      "thread-1",
		Slug:      "thread-1",
		UpdatedAt: oldUpdatedAt,
		Complete:  true,
		Entries:   []models.Entry{{Sources: []models.Source{{URL: "https://example.com"}}}},
	}
	if err := jsonExp.ExportThread(stale); err != nil {
		t.Fatalf("seed stale thread: %v", err)
	}
	sourcePaths, err := filepath.Glob(filepath.Join(dir, "threads", "*", "sources.json"))
	if err != nil {
		t.Fatalf("find sources file: %v", err)
	}
	if len(sourcePaths) != 1 {
		t.Fatalf("source paths = %v, want one", sourcePaths)
	}
	sourcesPath := sourcePaths[0]
	if err := os.Remove(sourcesPath); err != nil {
		t.Fatalf("remove sources file: %v", err)
	}
	if err := os.Mkdir(sourcesPath, 0755); err != nil {
		t.Fatalf("create blocking sources directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sourcesPath, "keep"), []byte("blocked"), 0600); err != nil {
		t.Fatalf("write blocking file: %v", err)
	}
	refs := []models.ThreadRef{{
		UUID:             stale.UUID,
		Slug:             stale.Slug,
		UpdatedAt:        oldUpdatedAt.Add(time.Hour),
		FetchedUpdatedAt: oldUpdatedAt,
	}}
	fetch := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		return &models.Thread{UUID: stale.UUID, Slug: stale.Slug, UpdatedAt: refs[0].UpdatedAt, Complete: true}, nil
	}

	cmd := &ExportCmd{Refresh: true}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil {
		t.Fatalf("fetchThreadDetails: %v", err)
	}
	if len(threads) != 0 {
		t.Fatalf("thread counted as successful after cleanup failure: %#v", threads)
	}
	if len(failures) != 1 || failures[0].Stage != models.ThreadExportStageWrite || !strings.Contains(failures[0].Error, "remove stale sources") {
		t.Fatalf("failures = %#v, want stale sources write failure", failures)
	}
	ref := models.ThreadRef{UUID: stale.UUID, Slug: stale.Slug}
	if _, err := jsonExp.LoadCompleteThread(ref); err == nil {
		t.Fatal("LoadCompleteThread accepted cache after cleanup failure")
	}
	partial, err := jsonExp.LoadThread(ref)
	if err != nil {
		t.Fatalf("LoadThread: %v", err)
	}
	if partial.Complete {
		t.Fatal("thread cache remains complete after cleanup failure")
	}
}

func TestFetchThreadDetailsCancellationTakesPrecedence(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	refs := []models.ThreadRef{{UUID: "thread-1"}, {UUID: "thread-2"}}
	fetch := func(_ context.Context, uuid string, _ *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		if uuid == "thread-1" {
			return nil, errors.New("ordinary failure")
		}
		return nil, fmt.Errorf("fetch stopped: %w", context.Canceled)
	}

	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if threads != nil {
		t.Fatalf("threads=%#v, want cancellation to abort successful result", threads)
	}
	if len(failures) != 1 || failures[0].UUID != "thread-1" {
		t.Fatalf("failures=%#v, want prior failure preserved for retry state", failures)
	}
}

func TestNeedsThreadFetchHonorsPersistedRetry(t *testing.T) {
	cached := &models.Thread{Complete: true}
	ref := models.ThreadRef{UUID: "thread-1", RetryRequired: true}
	if !needsThreadFetch(false, ref, cached, nil) {
		t.Fatal("needsThreadFetch = false, want persisted retry to force fetch")
	}
}

func TestPersistThreadRetryStateRoundTrips(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	index := &models.ThreadIndex{
		Threads:  []models.ThreadRef{{UUID: "thread-1"}, {UUID: "thread-2", RetryRequired: true}},
		Total:    2,
		Complete: true,
	}
	if err := jsonExp.SaveThreadIndex(index); err != nil {
		t.Fatalf("SaveThreadIndex: %v", err)
	}
	refs := []models.ThreadRef{{UUID: "thread-1", RetryRequired: true}, {UUID: "thread-2"}}
	if err := persistThreadRetryState(jsonExp, refs); err != nil {
		t.Fatalf("persistThreadRetryState: %v", err)
	}

	reloaded, err := jsonExp.LoadThreadIndex()
	if err != nil {
		t.Fatalf("LoadThreadIndex: %v", err)
	}
	if !reloaded.Threads[0].RetryRequired || reloaded.Threads[1].RetryRequired {
		t.Fatalf("retry state = %#v, want thread-1 only", reloaded.Threads)
	}
}

func TestFetchThreadDetailsPreCancelledContext(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	called := false
	fetch := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		called = true
		return nil, nil
	}
	cmd := &ExportCmd{}
	_, _, err := cmd.fetchThreadDetails(ctx, jsonExp, []models.ThreadRef{{UUID: "thread-1"}}, fetch)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("fetch called for pre-cancelled context")
	}
}

func TestFetchThreadDetailsCancellationPreservesPendingRetryState(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	refs := []models.ThreadRef{{UUID: "thread-1"}, {UUID: "thread-2"}}
	fetch := func(_ context.Context, uuid string, _ *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		cancel()
		return nil, fmt.Errorf("cancel %s: %w", uuid, context.Canceled)
	}

	cmd := &ExportCmd{}
	_, _, err := cmd.fetchThreadDetails(ctx, jsonExp, refs, fetch)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if !refs[0].RetryRequired || !refs[1].RetryRequired {
		t.Fatalf("retry state = %#v, want current and pending threads marked", refs)
	}
}

func TestAttachPreviousUpdatedAt(t *testing.T) {
	listed := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	fetched := listed.Add(-time.Hour)
	refs := []models.ThreadRef{{UUID: "watermarked", Slug: "new-slug"}, {UUID: "legacy"}, {UUID: "new"}}
	attachPreviousUpdatedAt(refs, []models.ThreadRef{
		{UUID: "watermarked", Slug: "old-slug", UpdatedAt: listed, FetchedUpdatedAt: fetched, CacheSlug: "cached-slug", RetryRequired: true},
		{UUID: "legacy", Slug: "legacy-slug", UpdatedAt: listed},
	})

	if got := refs[0]; !got.FetchedUpdatedAt.Equal(fetched) || !got.RetryRequired || got.CacheSlug != "cached-slug" || got.PreviousSlug != "old-slug" {
		t.Errorf("watermarked ref = %+v, want the saved watermark, retry flag and slugs", got)
	}
	// LoadThreadIndex migrates old indexes; here a missing watermark must stay
	// missing instead of taking the listing time.
	if got := refs[1]; !got.FetchedUpdatedAt.IsZero() || got.CacheSlug != "" || got.PreviousSlug != "legacy-slug" {
		t.Errorf("unknown-watermark ref = %+v, want no watermark", got)
	}
	if got := refs[2]; !got.FetchedUpdatedAt.IsZero() || got.CacheSlug != "" || got.RetryRequired {
		t.Errorf("new ref = %+v, want no carried state", got)
	}
}

// An interrupted --refresh used to save the new listing time as if the detail
// had been fetched, so the next --refresh skipped the stale cached thread.
func TestInterruptedRefreshStillRefetchesChangedThread(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	t0 := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	if err := jsonExp.ExportThread(&models.Thread{UUID: "a", Slug: "a", UpdatedAt: t0, Complete: true}); err != nil {
		t.Fatal(err)
	}
	if err := jsonExp.SaveThreadIndex(&models.ThreadIndex{
		Threads:  []models.ThreadRef{{UUID: "a", Slug: "a", UpdatedAt: t0, FetchedUpdatedAt: t0}},
		Total:    1,
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	listed := []models.Thread{{UUID: "a", Slug: "a", UpdatedAt: t1}}
	cmd := &ExportCmd{Refresh: true}

	// Run 1: the listing sees the change, then fails on a later page.
	_, err := cmd.freshListThreads(context.Background(), jsonExp, func(context.Context, func(int)) ([]models.Thread, error) {
		return listed, errors.New("page 2 failed")
	})
	if err == nil {
		t.Fatal("freshListThreads: want the listing error")
	}

	// Run 2: the listing succeeds with the same timestamp.
	refs, err := cmd.freshListThreads(context.Background(), jsonExp, func(context.Context, func(int)) ([]models.Thread, error) {
		return listed, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var fetched []string
	getThread := func(_ context.Context, uuid string, _ *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		fetched = append(fetched, uuid)
		return &models.Thread{UUID: uuid, UpdatedAt: t1, Complete: true}, nil
	}
	if _, _, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, getThread); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fetched, []string{"a"}) {
		t.Fatalf("fetched = %v, want the changed thread fetched again", fetched)
	}
	if refs[0].RetryRequired || !refs[0].FetchedUpdatedAt.Equal(t1) {
		t.Errorf("ref after fetch = %+v, want retry cleared and watermark t1", refs[0])
	}
}

func TestRefreshWithoutChangesFetchesNothing(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	t0 := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	if err := jsonExp.ExportThread(&models.Thread{UUID: "a", Slug: "a", UpdatedAt: t0, Complete: true}); err != nil {
		t.Fatal(err)
	}
	if err := jsonExp.SaveThreadIndex(&models.ThreadIndex{
		Threads:  []models.ThreadRef{{UUID: "a", Slug: "a", UpdatedAt: t0, FetchedUpdatedAt: t0}},
		Total:    1,
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	cmd := &ExportCmd{Refresh: true}
	refs, err := cmd.freshListThreads(context.Background(), jsonExp, func(context.Context, func(int)) ([]models.Thread, error) {
		return []models.Thread{{UUID: "a", Slug: "a", UpdatedAt: t0}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	getThread := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		t.Fatal("unchanged thread was fetched again")
		return nil, nil
	}
	threads, _, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, getThread)
	if err != nil || len(threads) != 1 {
		t.Fatalf("threads = %d, err = %v; want the cached thread", len(threads), err)
	}
}

func TestFetchThreadDetailsCanceledWithEverythingCached(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	if err := jsonExp.ExportThread(&models.Thread{UUID: "a", Slug: "a", Complete: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	getThread := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		t.Fatal("canceled run fetched a thread")
		return nil, nil
	}
	cmd := &ExportCmd{}
	_, _, err := cmd.fetchThreadDetails(ctx, jsonExp, []models.ThreadRef{{UUID: "a", Slug: "a"}}, getThread)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestApplyThreadRefMetadataSpaceMembership(t *testing.T) {
	thread := &models.Thread{SpaceUUID: "space-a"}
	if applyThreadRefMetadata(thread, models.ThreadRef{}) || thread.SpaceUUID != "space-a" {
		t.Fatalf("legacy ref changed the space to %q", thread.SpaceUUID)
	}
	if !applyThreadRefMetadata(thread, models.ThreadRef{SpaceKnown: true}) || thread.SpaceUUID != "" {
		t.Fatalf("current listing without a space left %q", thread.SpaceUUID)
	}
}

// A thread whose fetch watermark is unknown must be fetched on the next
// --refresh, even after a plain run re-listed it without fetching.
func TestUnknownWatermarkSurvivesPlainRelist(t *testing.T) {
	jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
	t1 := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	if err := jsonExp.ExportThread(&models.Thread{UUID: "a", Slug: "a", Complete: true}); err != nil {
		t.Fatal(err)
	}
	if err := jsonExp.SaveThreadIndex(&models.ThreadIndex{Threads: []models.ThreadRef{{UUID: "a", Slug: "a"}}, Total: 1}); err != nil {
		t.Fatal(err)
	}
	list := func(context.Context, func(int)) ([]models.Thread, error) {
		return []models.Thread{{UUID: "a", Slug: "a", UpdatedAt: t1}}, nil
	}
	if _, err := (&ExportCmd{}).freshListThreads(context.Background(), jsonExp, list); err != nil {
		t.Fatal(err)
	}
	refs, err := (&ExportCmd{Refresh: true}).freshListThreads(context.Background(), jsonExp, list)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := jsonExp.LoadCompleteThread(refs[0])
	if !needsThreadFetch(true, refs[0], cached, err) {
		t.Fatalf("ref = %+v, want a fetch because the cached detail's version is unknown", refs[0])
	}
}

// A listing without a slug must not make the run forget where the detail is.
func TestFetchThreadDetailsKeepsCacheSlugWhenListingHasNone(t *testing.T) {
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	if err := jsonExp.ExportThread(&models.Thread{UUID: "thread-1", Slug: "old-slug", Complete: true}); err != nil {
		t.Fatal(err)
	}
	refs := []models.ThreadRef{{UUID: "thread-1", CacheSlug: "old-slug"}}
	fetch := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
		t.Fatal("fetch called for a cached thread")
		return nil, nil
	}
	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil || len(failures) != 0 || len(threads) != 1 {
		t.Fatalf("threads=%d failures=%v err=%v", len(threads), failures, err)
	}
	if refs[0].CacheSlug != "old-slug" {
		t.Fatalf("cache slug = %q, want old-slug kept", refs[0].CacheSlug)
	}
	if _, err := jsonExp.LoadThread(refs[0]); err != nil {
		t.Fatalf("cached thread no longer found: %v", err)
	}
}

// A checkpoint written under a new slug must win over the older copy under the
// previous cache slug, even when the fetch then fails.
func TestFetchThreadDetailsCheckpointMovesCacheSlug(t *testing.T) {
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	if err := jsonExp.ExportThread(&models.Thread{UUID: "thread-1", Slug: "a", Title: "STALE"}); err != nil {
		t.Fatal(err)
	}
	refs := []models.ThreadRef{{UUID: "thread-1", Slug: "b", CacheSlug: "a"}}
	fetch := func(_ context.Context, _ string, _ *models.Thread, onPage func(*models.Thread) error) (*models.Thread, error) {
		if err := onPage(&models.Thread{UUID: "thread-1", Slug: "b", Title: "NEW"}); err != nil {
			return nil, err
		}
		return nil, errors.New("page 2 failed")
	}
	cmd := &ExportCmd{}
	if _, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch); err != nil || len(failures) != 1 {
		t.Fatalf("failures=%v err=%v, want one fetch failure", failures, err)
	}
	if refs[0].CacheSlug != "b" {
		t.Fatalf("cache slug = %q, want b", refs[0].CacheSlug)
	}
	// Even an index that still says "a" (the run stopped before saving it)
	// must not find the older copy.
	got, err := jsonExp.LoadThread(models.ThreadRef{UUID: "thread-1", Slug: "b", CacheSlug: "a"})
	if err != nil || got.Title != "NEW" {
		t.Fatalf("LoadThread = %+v, %v; want the NEW checkpoint", got, err)
	}
}

// Slugs that name the same directory must not delete the cache just written.
func TestFetchThreadDetailsKeepsCacheWhenSlugsShareDirectory(t *testing.T) {
	for _, tc := range []struct{ old, current string }{
		{"My-Slug", "my-slug"},
		{"a--b", "a-b"},
	} {
		t.Run(tc.current, func(t *testing.T) {
			jsonExp := &export.JSONExporter{OutputDir: t.TempDir()}
			refs := []models.ThreadRef{{UUID: "thread-1", Slug: tc.current, CacheSlug: tc.old}}
			fetch := func(context.Context, string, *models.Thread, func(*models.Thread) error) (*models.Thread, error) {
				return &models.Thread{UUID: "thread-1", Slug: tc.current, Complete: true}, nil
			}
			cmd := &ExportCmd{}
			threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
			if err != nil || len(failures) != 0 || len(threads) != 1 {
				t.Fatalf("threads=%d failures=%v err=%v, want the fresh thread", len(threads), failures, err)
			}
		})
	}
}

// When the old copy cannot be removed, the index must still point at the new
// checkpoint, so a retry does not resume the older one.
func TestFetchThreadDetailsDropFailureKeepsNewCacheSlug(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("needs Unix directory permissions (not root, not Windows)")
	}
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	stale := &models.Thread{UUID: "thread-1", Slug: "a", Title: "STALE", NextCursor: "c1"}
	if err := jsonExp.ExportThread(stale); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "threads", "a-*"))
	if len(matches) != 1 {
		t.Fatalf("stale dirs = %v", matches)
	}
	staleDir := matches[0]
	refs := []models.ThreadRef{{UUID: "thread-1", Slug: "b", CacheSlug: "a"}}
	fetch := func(_ context.Context, _ string, _ *models.Thread, onPage func(*models.Thread) error) (*models.Thread, error) {
		if err := os.Chmod(staleDir, 0o500); err != nil {
			return nil, err
		}
		defer os.Chmod(staleDir, 0o700)
		return nil, onPage(&models.Thread{UUID: "thread-1", Slug: "b", Title: "CURRENT", NextCursor: "c2"})
	}
	cmd := &ExportCmd{}
	_, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil || len(failures) != 1 {
		t.Fatalf("failures=%v err=%v, want one failure", failures, err)
	}
	if refs[0].CacheSlug != "b" {
		t.Fatalf("cache slug = %q, want b", refs[0].CacheSlug)
	}
	got, err := jsonExp.LoadThread(refs[0])
	if err != nil || got.Title != "CURRENT" {
		t.Fatalf("LoadThread = %+v, %v; want the CURRENT checkpoint", got, err)
	}
}

// A checkpoint left by a fetch of an older version of the thread must not be
// resumed, or the export would mix old entries with a current watermark.
func TestFetchThreadDetailsDoesNotResumeCheckpointFromOlderListing(t *testing.T) {
	dir := t.TempDir()
	jsonExp := &export.JSONExporter{OutputDir: dir}
	noon := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	one := noon.Add(time.Hour)
	old := &models.Thread{
		UUID: "thread-1", Slug: "a", UpdatedAt: noon, NextCursor: "old-cursor", ListedUpdatedAt: noon,
		Entries: []models.Entry{{UUID: "e1", Query: "STALE"}},
	}
	if err := jsonExp.ExportThread(old); err != nil {
		t.Fatal(err)
	}
	refs := []models.ThreadRef{{UUID: "thread-1", Slug: "a", UpdatedAt: one, CacheSlug: "a", FetchedUpdatedAt: noon.Add(-time.Hour), RetryRequired: true}}

	var gotResume *models.Thread
	fetch := func(_ context.Context, _ string, resume *models.Thread, _ func(*models.Thread) error) (*models.Thread, error) {
		gotResume = resume
		return &models.Thread{UUID: "thread-1", Slug: "a", UpdatedAt: one, Complete: true,
			Entries: []models.Entry{{UUID: "e1", Query: "CURRENT"}}}, nil
	}
	cmd := &ExportCmd{}
	threads, failures, err := cmd.fetchThreadDetails(context.Background(), jsonExp, refs, fetch)
	if err != nil || len(failures) != 0 {
		t.Fatalf("failures=%v err=%v", failures, err)
	}
	if gotResume != nil {
		t.Fatalf("resumed from %q, want a fresh fetch", gotResume.NextCursor)
	}
	if len(threads) != 1 || threads[0].Entries[0].Query != "CURRENT" {
		t.Fatalf("threads = %+v, want CURRENT", threads)
	}
	if !refs[0].FetchedUpdatedAt.Equal(one) {
		t.Fatalf("watermark = %v, want %v", refs[0].FetchedUpdatedAt, one)
	}
	saved, err := jsonExp.LoadThread(refs[0])
	if err != nil || !saved.ListedUpdatedAt.Equal(one) {
		t.Fatalf("saved = %+v, %v; want listed_updated_at %v", saved, err, one)
	}
}
