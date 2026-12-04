package export

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/clappingmonkey/deplexity/internal/models"
)

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// pruneFixture is an export folder with one space "A".
type pruneFixture struct {
	out, threads string
	spaces       []models.Space
}

func newPruneFixture(t *testing.T, members ...string) pruneFixture {
	t.Helper()
	out := t.TempDir()
	spaces := []models.Space{{UUID: "space-a", Name: "A", ThreadUUIDs: members}}
	return pruneFixture{
		out:     out,
		threads: filepath.Join(out, "spaces", spaceDirNames(spaces)[0], "threads"),
		spaces:  spaces,
	}
}

func (f pruneFixture) copyDir(slug, uuid string, files ...string) string {
	dir := filepath.Join(f.threads, threadDirName(slug, uuid))
	for _, file := range files {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, file), []byte("x"), 0o600)
	}
	return dir
}

func (f pruneFixture) prune(t *testing.T, refs []models.ThreadRef, threads []models.Thread) int {
	t.Helper()
	removed, err := PruneSpaceThreads(context.Background(), f.out, f.spaces, refs, threads)
	if err != nil {
		t.Fatal(err)
	}
	return removed
}

const tempName = ".thread.pdf.tmp-ABCDEFGHIJKLMNOPQRSTUVWXYZ"

func TestPruneSpaceThreads(t *testing.T) {
	f := newPruneFixture(t, "kept", "renamed")
	kept := f.copyDir("kept-slug", "kept", "thread.json")
	renamedNow := f.copyDir("new-slug", "renamed", "thread.json")
	renamedOld := f.copyDir("old-slug", "renamed", "thread.json")
	left := f.copyDir("left-slug", "left", "thread.json", "thread.md", "thread.pdf", "sources.json", tempName)
	tempOnly := f.copyDir("temp-slug", "temp", tempName)
	userFile := f.copyDir("a-slug", "a", "thread.json", "notes.txt")
	userDot := f.copyDir("b-slug", "b", "thread.json", ".notes")
	userTemp := f.copyDir("c-slug", "c", "thread.json", ".backup.tmp-1")
	userSubdir := f.copyDir("d-slug", "d", "thread.json")
	writeTestFile(t, filepath.Join(userSubdir, "sub", "x"))
	userDir := filepath.Join(f.threads, "my-notes")
	writeTestFile(t, filepath.Join(userDir, "thread.json"))

	refs := []models.ThreadRef{{UUID: "kept", Slug: "kept-slug"}, {UUID: "renamed", Slug: "new-slug"}, {UUID: "left", Slug: "left-slug"}}
	threads := []models.Thread{{UUID: "kept", Slug: "kept-slug"}, {UUID: "renamed", Slug: "new-slug"}}

	if removed := f.prune(t, refs, threads); removed != 3 {
		t.Errorf("removed = %d, want 3", removed)
	}
	for _, tc := range []struct {
		name string
		dir  string
		want bool
	}{
		{"current member", kept, true},
		{"renamed member, current folder", renamedNow, true},
		{"renamed member, old folder", renamedOld, false},
		{"thread that left the space", left, false},
		{"copy holding only a leftover temp file", tempOnly, false},
		{"copy with a file the user added", userFile, true},
		{"copy with a user dotfile", userDot, true},
		{"copy with a temp-like user file", userTemp, true},
		{"copy with a subdirectory", userSubdir, true},
		{"folder without a thread identity", userDir, true},
	} {
		if got := exists(t, tc.dir); got != tc.want {
			t.Errorf("%s: exists = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPruneSpaceThreadsKeepsCopiesOfMembersNotExported(t *testing.T) {
	// Renamed in the listing, but the detail fetch failed this run: the
	// copy under the old slug is all the space folder has.
	f := newPruneFixture(t, "t")
	old := f.copyDir("old-slug", "t", "thread.json")
	refs := []models.ThreadRef{{UUID: "t", Slug: "new-slug", CacheSlug: "old-slug", RetryRequired: true}}
	if removed := f.prune(t, refs, nil); removed != 0 || !exists(t, old) {
		t.Errorf("removed = %d; the only copy of a failed member was deleted", removed)
	}
}

func TestPruneSpaceThreadsKeepsOldFolderWithFormatsNotRewritten(t *testing.T) {
	// A later --format pdf run after a rename wrote only thread.pdf.
	f := newPruneFixture(t, "t")
	old := f.copyDir("old-slug", "t", "thread.json", "thread.md")
	f.copyDir("new-slug", "t", "thread.pdf")
	refs := []models.ThreadRef{{UUID: "t", Slug: "new-slug"}}
	threads := []models.Thread{{UUID: "t", Slug: "new-slug"}}
	if removed := f.prune(t, refs, threads); removed != 0 || !exists(t, old) {
		t.Fatalf("removed = %d; old folder lost formats the new one lacks", removed)
	}

	// A full run then rewrites them, and the old folder goes.
	f.copyDir("new-slug", "t", "thread.json", "thread.md")
	if removed := f.prune(t, refs, threads); removed != 1 || exists(t, old) {
		t.Errorf("removed = %d; old folder kept after a full run", removed)
	}
}

func TestPruneSpaceThreadsKeepsDifferentlyCasedCurrentFolder(t *testing.T) {
	f := newPruneFixture(t, "t")
	name := threadDirName("slug", "t")
	upper := filepath.Join(f.threads, strings.ToUpper(name[:1])+name[1:])
	writeTestFile(t, filepath.Join(upper, "thread.json"))
	refs := []models.ThreadRef{{UUID: "t", Slug: "slug"}}
	threads := []models.Thread{{UUID: "t", Slug: "slug"}}
	if removed := f.prune(t, refs, threads); removed != 0 || !exists(t, upper) {
		t.Errorf("removed = %d; current folder with other case deleted", removed)
	}
}

func TestPruneSpaceThreadsRemovesDepartedFolderWithUppercaseSuffix(t *testing.T) {
	f := newPruneFixture(t)
	upper := filepath.Join(f.threads, strings.ToUpper(threadDirName("slug", "gone")))
	writeTestFile(t, filepath.Join(upper, "thread.json"))
	refs := []models.ThreadRef{{UUID: "other", Slug: "other"}}
	if removed := f.prune(t, refs, nil); removed != 1 || exists(t, upper) {
		t.Errorf("removed = %d; departed folder with uppercase suffix kept", removed)
	}
}

func TestIsThreadCopyName(t *testing.T) {
	long := strings.Repeat("x", 200)
	for _, tc := range []struct{ slug, uuid string }{
		{"slug", "t"},
		{"", "c0ffee00-1234-5678-9abc-def012345678"},
		{long, "uuid"},
		{"Ünïcode Title!", "uuid"},
		{"..", ".."},
	} {
		name := threadDirName(tc.slug, tc.uuid)
		if !isThreadCopyName(name) || !isThreadCopyName(strings.ToUpper(name)) {
			t.Errorf("threadDirName(%q, %q) = %q not recognized", tc.slug, tc.uuid, name)
		}
	}
	// Every name the exporters can produce must stay recognizable.
	values := []string{
		"", "slug", "-a-", "a--b", ".", "..", "...", ".-.", "unnamed", "x.",
		"abcdefg-hij", "abcdefgh.ij", "a b c", "Ünï", "--", "id", "thread",
		strings.Repeat("y-", 80), strings.Repeat("z", 130) + ".-x",
	}
	for _, slug := range values {
		for _, uuid := range values[1:] { // threadDirName needs a UUID
			name := threadDirName(slug, uuid)
			if !isThreadCopyName(name) {
				t.Errorf("threadDirName(%q, %q) = %q not recognized", slug, uuid, name)
			}
		}
	}

	hash := strings.Repeat("a", 64)
	for _, name := range []string{
		"REPORTS-" + strings.ToUpper(hash), // no readable part before the UUID prefix
		"rapports-é-" + hash,               // exporters only write ASCII
		strings.Repeat("r", 125) + "-id-" + hash,
		"notes-id-" + hash[:63],
		"-REPORTS-ID-" + hash,     // sanitizing trims leading dashes
		"REPORTS--ID-" + hash,     // and collapses doubled ones
		"REPORTS-UNNAMED-" + hash, // that UUID prefix becomes "id"
		".-ID-" + hash,            // a "." readable part becomes "thread"
		"reports-id.-" + hash,     // a short prefix is right-trimmed
		"notes",
	} {
		if isThreadCopyName(name) {
			t.Errorf("isThreadCopyName(%q) = true", name)
		}
	}
}

func TestPruneSpaceThreadsKeepsFoldersExportersCannotMake(t *testing.T) {
	f := newPruneFixture(t)
	hash := strings.Repeat("A", 64)
	var dirs []string
	for _, name := range []string{
		"REPORTS-" + hash, "rapports-é-" + hash, strings.Repeat("r", 125) + "-id-" + hash,
		"-REPORTS-ID-" + hash, "REPORTS--ID-" + hash, "REPORTS-UNNAMED-" + hash, ".-ID-" + hash,
	} {
		dir := filepath.Join(f.threads, name)
		writeTestFile(t, filepath.Join(dir, "thread.json"))
		dirs = append(dirs, dir)
	}
	refs := []models.ThreadRef{{UUID: "other", Slug: "other"}}
	if removed := f.prune(t, refs, nil); removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
	for _, dir := range dirs {
		if !exists(t, dir) {
			t.Errorf("%s deleted", filepath.Base(dir))
		}
	}
}

func TestPruneSpaceThreadsSkipsSymlinkedFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	outside := t.TempDir()
	victim := filepath.Join(outside, "threads", threadDirName("s", "gone"))
	writeTestFile(t, filepath.Join(victim, "thread.json"))

	// The threads folder of the space is a symlink.
	f := newPruneFixture(t)
	if err := os.MkdirAll(filepath.Dir(f.threads), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "threads"), f.threads); err != nil {
		t.Fatal(err)
	}
	f.prune(t, nil, nil)

	// The space folder itself is a symlink.
	g := newPruneFixture(t)
	if err := os.MkdirAll(filepath.Join(g.out, "spaces"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Dir(g.threads)); err != nil {
		t.Fatal(err)
	}
	g.prune(t, nil, nil)

	// A thread copy is a symlink.
	h := newPruneFixture(t)
	if err := os.MkdirAll(h.threads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(h.threads, threadDirName("s", "gone"))); err != nil {
		t.Fatal(err)
	}
	h.prune(t, nil, nil)

	if !exists(t, filepath.Join(victim, "thread.json")) {
		t.Fatal("prune deleted a file outside the export through a symlink")
	}
}

func TestPruneSpaceThreadsIgnoresOtherSpacesAndMissingFolders(t *testing.T) {
	f := newPruneFixture(t)
	gone := []models.Space{{UUID: "gone", Name: "Gone"}}
	dir := filepath.Join(f.out, "spaces", spaceDirNames(gone)[0], "threads", threadDirName("s", "t"))
	writeTestFile(t, filepath.Join(dir, "thread.json"))
	if removed := f.prune(t, nil, nil); removed != 0 || !exists(t, dir) {
		t.Errorf("removed = %d; a space that is not in this run was touched", removed)
	}
}

func TestPruneSpaceThreadsStopsWhenCanceled(t *testing.T) {
	f := newPruneFixture(t)
	dir := f.copyDir("s", "t", "thread.json")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PruneSpaceThreads(ctx, f.out, f.spaces, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !exists(t, dir) {
		t.Error("copy removed after cancellation")
	}
}

func TestPruneSpaceThreadsKeepsOldFolderWithoutRealCurrentFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	refs := []models.ThreadRef{{UUID: "t", Slug: "new-slug"}}
	threads := []models.Thread{{UUID: "t", Slug: "new-slug"}}

	// No current folder at all.
	f := newPruneFixture(t, "t")
	old := f.copyDir("old-slug", "t", "thread.md")
	if removed := f.prune(t, refs, threads); removed != 0 || !exists(t, old) {
		t.Errorf("removed = %d; old folder deleted with no current folder", removed)
	}

	// The current folder is a symlink to a folder that has the file.
	g := newPruneFixture(t, "t")
	old = g.copyDir("old-slug", "t", "thread.md")
	elsewhere := t.TempDir()
	writeTestFile(t, filepath.Join(elsewhere, "thread.md"))
	if err := os.Symlink(elsewhere, filepath.Join(g.threads, threadDirName("new-slug", "t"))); err != nil {
		t.Fatal(err)
	}
	if removed := g.prune(t, refs, threads); removed != 0 || !exists(t, old) {
		t.Errorf("removed = %d; old folder deleted for a symlinked current folder", removed)
	}
}

func TestPruneSpaceThreadsUsesTheExportersFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	// out = "shortcut/../export": exporters clean it to base/export, while
	// the OS would resolve it through the symlink to base/elsewhere/export.
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "elsewhere", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "elsewhere", "inner"), filepath.Join(base, "shortcut")); err != nil {
		t.Fatal(err)
	}
	spaces := []models.Space{{UUID: "space-a", Name: "A"}}
	rel := filepath.Join("spaces", spaceDirNames(spaces)[0], "threads", threadDirName("s", "gone"), "thread.json")
	ours := filepath.Join(base, "export", rel)
	other := filepath.Join(base, "elsewhere", "export", rel)
	writeTestFile(t, ours)
	writeTestFile(t, other)

	out := filepath.Join(base, "shortcut") + string(filepath.Separator) + ".." + string(filepath.Separator) + "export"
	if _, err := PruneSpaceThreads(context.Background(), out, spaces, nil, nil); err != nil {
		t.Fatal(err)
	}
	if exists(t, ours) || !exists(t, other) {
		t.Errorf("pruned the wrong tree: ours exists = %v, other exists = %v", exists(t, ours), exists(t, other))
	}
}
