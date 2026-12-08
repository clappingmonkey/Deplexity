package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/clappingmonkey/deplexity/internal/export"
	"github.com/clappingmonkey/deplexity/internal/models"
	"github.com/schollz/progressbar/v3"
)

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
		if indexServableFromCache(index) && cmd.wantArtifacts() && !hasContextUUIDs(index.Threads) {
			// Written before artifacts were exported: without context UUIDs
			// no artifact can be matched to its thread. Listing again is
			// cheap and fills them in; cached details are reused.
			fmt.Println("Cached thread list has no artifact links yet; listing threads again")
		} else if indexServableFromCache(index) {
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
	// With -v the client logs every request to stderr, so a progress counter
	// redrawn in place with \r would end up glued to those lines.
	if cmd.verbose {
		fmt.Println("Fetching thread list...")
	} else {
		fmt.Print("Fetching thread list...")
	}

	index := &models.ThreadIndex{Complete: false}
	previous, err := jsonExp.LoadThreadIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n  Warning: could not read cached thread list: %v\n", err)
		previous = nil
	}

	threads, err := listThreads(ctx, func(n int) {
		if !cmd.verbose {
			fmt.Printf("\rFetching thread list... %d", n)
		}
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
		if !cmd.DryRun {
			_ = jsonExp.SaveThreadIndex(index)
		}
		return nil, err
	}
	index.Threads = refs
	index.Total = len(refs)

	if cmd.verbose {
		fmt.Printf("%d threads found\n", len(threads))
	} else {
		fmt.Printf("\rFetching thread list... %d threads found\n", len(threads))
	}

	if cmd.DryRun {
		return refs, nil
	}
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

// hasContextUUIDs reports whether any ref knows its thread's context UUID.
// Indexes from builds before artifact export have none.
func hasContextUUIDs(refs []models.ThreadRef) bool {
	return slices.ContainsFunc(refs, func(r models.ThreadRef) bool { return r.ContextUUID != "" })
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
		refs = append(refs, models.ThreadRef{UUID: t.UUID, Slug: t.Slug, Title: t.Title, SpaceUUID: t.SpaceUUID, ContextUUID: t.ContextUUID, SpaceKnown: true, UpdatedAt: t.UpdatedAt})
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
			// -v already logs each request; a redrawn bar would mix with it.
			progressbar.OptionSetVisibility(!cmd.verbose),
		)

		for _, refIndex := range missing {
			ref := &refs[refIndex]
			select {
			case <-ctx.Done():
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
				fmt.Printf("%s  Resuming thread %s (%d entries so far)\n", barBreak(cmd.verbose), ref.UUID, len(resume.Entries))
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
		if !cmd.verbose {
			fmt.Println()
		}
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
	if ref.ContextUUID != "" && thread.ContextUUID != ref.ContextUUID {
		thread.ContextUUID = ref.ContextUUID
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
