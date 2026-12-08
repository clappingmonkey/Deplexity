package export

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/clappingmonkey/deplexity/internal/models"
)

func TestSafeComponent(t *testing.T) {
	tests := map[string]string{
		"Report Q1.PDF":         "Report Q1.PDF",
		"Ünïcode name.txt":      "Ünïcode name.txt",
		"a/b\\c:d*e?f\"g<h>i|j": "a_b_c_d_e_f_g_h_i_j",
		"tab\there":             "tab_here",
		"trailing. . ":          "trailing",
		"  leading":             "leading",
		"":                      "_",
		".":                     "_",
		"..":                    "_",
		"...":                   "_",
		"CON":                   "_CON",
		"nul.txt":               "_nul.txt",
		"Com1.tar.gz":           "_Com1.tar.gz",
		"COM¹":                  "_COM¹",
		"console.txt":           "console.txt",
		".hidden":               ".hidden",
		"bad\xffutf8":           "bad_utf8",
	}
	// Cutting the name exposes a device name, which still gets the prefix.
	tests["CON"+strings.Repeat(" ", 197)+"X.txt"] = "_CON.txt"
	for in, want := range tests {
		if got := safeComponent(in); got != want {
			t.Errorf("safeComponent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSafeComponentTruncatesAtCharacterBoundary(t *testing.T) {
	name := strings.Repeat("é", 150) + ".docx"
	got := safeComponent(name)
	if len(got) > maxComponentLength {
		t.Fatalf("len = %d, want <= %d", len(got), maxComponentLength)
	}
	if !strings.HasSuffix(got, ".docx") {
		t.Errorf("extension lost: %q", got)
	}
	if !strings.HasPrefix(got, "é") || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("cut inside a character: %q", got)
	}
}

func TestProjectFilePathsKeepStructureAndAvoidCollisions(t *testing.T) {
	files := []models.ProjectFile{
		{Path: "docs/Readme.md"},
		{Path: "Docs/readme.md"},
		{Path: "../../etc/passwd"},
		{Path: "/abs/x.txt"},
		{Path: "notes"},
		{Path: "notes/a.txt"},
		{Path: "a\\b.txt"},
		{Path: "Report.pdf"},
	}
	got := ProjectFilePaths(files)

	// "Docs" sorts first and keeps its name; "docs" differs only in case.
	if got[1] != "Docs/readme.md" || !strings.HasPrefix(got[0], "docs-") || !strings.HasSuffix(got[0], "/Readme.md") {
		t.Errorf("case collision = %q, %q", got[0], got[1])
	}
	if got[7] != "Report.pdf" {
		t.Errorf("case not kept: %q", got[7])
	}
	if got[2] != "etc/passwd" || got[3] != "abs/x.txt" {
		t.Errorf("escaping paths = %q, %q", got[2], got[3])
	}
	if got[6] != "a/b.txt" {
		t.Errorf("backslash path = %q", got[6])
	}
	seen := map[string]bool{}
	dirs := map[string]bool{}
	for _, p := range got {
		key := strings.ToLower(p)
		if seen[key] {
			t.Errorf("collision on %q in %q", p, got)
		}
		seen[key] = true
		for d := filepath.ToSlash(filepath.Dir(p)); d != "."; d = filepath.ToSlash(filepath.Dir(d)) {
			dirs[strings.ToLower(d)] = true
		}
		if strings.Contains(p, "..") || strings.HasPrefix(p, "/") {
			t.Errorf("unsafe path %q", p)
		}
	}
	for p := range seen {
		if dirs[p] {
			t.Errorf("%q is both a file and a folder in %q", p, got)
		}
	}
	// Stable across calls and input order.
	reversed := make([]models.ProjectFile, len(files))
	for i := range files {
		reversed[len(files)-1-i] = files[i]
	}
	again := ProjectFilePaths(reversed)
	for i := range files {
		if again[len(files)-1-i] != got[i] {
			t.Errorf("path of %q depends on order: %q vs %q", files[i].Path, got[i], again[len(files)-1-i])
		}
	}
}

func TestArtifactPaths(t *testing.T) {
	day := time.Date(2026, 7, 12, 13, 0, 0, 0, time.UTC)
	artifacts := []models.Artifact{
		{ID: "id-one-123456", Type: "GENERATED_IMAGE", Filename: "Cat.png", CreatedAt: day},
		{ID: "id-two-abcdef", Type: "GENERATED_IMAGE", Filename: "cat.png", CreatedAt: day},
		{ID: "id-three", Type: "APP", Filename: "../evil.html"},
		{ID: "id-four", Type: "CHART", Caption: "Sales: Q1/Q2"},
	}
	got := ArtifactPaths(artifacts)
	want := []string{
		"artifacts/generated_image/2026-07-12-Cat-id-one-1.png",
		"artifacts/generated_image/2026-07-12-cat-id-two-a.png",
		"artifacts/app/undated-evil.html",
		"artifacts/chart/undated-Q2",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("path[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func openTestRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

func TestSaveFileWritesAtomically(t *testing.T) {
	root, dir := openTestRoot(t)
	n, err := SaveFile(context.Background(), root, "spaces/s/files/a b/c.txt", func(w io.Writer) (int64, error) {
		k, err := io.WriteString(w, "hello")
		return int64(k), err
	})
	if err != nil || n != 5 {
		t.Fatalf("SaveFile = %d, %v", n, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "spaces", "s", "files", "a b", "c.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("content = %q, %v", data, err)
	}
	if !FileUpToDate(root, "spaces/s/files/a b/c.txt", 5) || FileUpToDate(root, "spaces/s/files/a b/c.txt", 6) {
		t.Error("FileUpToDate does not compare the size")
	}
}

func TestSaveFileLeavesNothingOnFailure(t *testing.T) {
	root, dir := openTestRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	_, err := SaveFile(context.Background(), root, "old.txt", func(w io.Writer) (int64, error) {
		_, _ = io.WriteString(w, "partial")
		return 7, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	assertOnly(t, dir, "old.txt")
	if data, _ := os.ReadFile(filepath.Join(dir, "old.txt")); string(data) != "old" {
		t.Errorf("old file changed: %q", data)
	}

	ctx, cancel := context.WithCancel(context.Background())
	_, err = SaveFile(ctx, root, "new.txt", func(w io.Writer) (int64, error) {
		cancel()
		return 0, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertOnly(t, dir, "old.txt")
}

func TestSaveFileStaysInsideRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	root, dir := openTestRoot(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	write := func(w io.Writer) (int64, error) { return 0, nil }
	for _, rel := range []string{"link/x.txt", "../x.txt"} {
		if _, err := SaveFile(context.Background(), root, rel, write); err == nil {
			t.Errorf("SaveFile(%q) wrote outside the root", rel)
		}
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Errorf("files outside the root: %v", entries)
	}
	// A symlink at the target is replaced, not followed.
	target := filepath.Join(outside, "target.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "file.txt")); err != nil {
		t.Fatal(err)
	}
	if FileUpToDate(root, "file.txt", 4) {
		t.Error("a symlink counts as up to date")
	}
	if _, err := SaveFile(context.Background(), root, "file.txt", func(w io.Writer) (int64, error) {
		k, err := io.WriteString(w, "new")
		return int64(k), err
	}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "keep" {
		t.Errorf("symlink target changed: %q", data)
	}
}

func TestArtifactIndexRoundTrip(t *testing.T) {
	root, dir := openTestRoot(t)
	idx, err := LoadArtifactIndex(root)
	if err != nil || len(idx.Artifacts) != 0 {
		t.Fatalf("missing index = %+v, %v", idx, err)
	}
	in := []models.Artifact{{ID: "a1", Type: "APP", File: "artifacts/app/x.html", Size: 3, Location: "https://secret.example.test/?sig=1"}}
	if err := WriteArtifactIndex(context.Background(), root, in); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "artifacts", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret") {
		t.Errorf("signed location written to index: %s", data)
	}
	idx, err = LoadArtifactIndex(root)
	if err != nil || len(idx.Artifacts) != 1 || idx.Artifacts[0].File != "artifacts/app/x.html" || idx.Version != indexVersion {
		t.Fatalf("index = %+v, %v", idx, err)
	}

	if err := WriteArtifactIndex(context.Background(), root, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "artifacts", "index.json")); !strings.Contains(string(data), `"artifacts": []`) {
		t.Errorf("empty index = %s", data)
	}
}

func TestIndexesStayInsideRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	root, dir := openTestRoot(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "artifacts")); err != nil {
		t.Fatal(err)
	}
	if err := WriteArtifactIndex(context.Background(), root, nil); err == nil {
		t.Error("index written through a symlinked folder")
	}
	assertOnly(t, outside)
	if _, err := LoadArtifactIndex(root); err == nil {
		t.Error("index read through a symlinked folder")
	}
}

func TestProjectFileIndexRoundTrip(t *testing.T) {
	root, _ := openTestRoot(t)
	rel := ProjectFileIndexPath("spaces/s/files")
	if rel != "spaces/s/files.json" {
		t.Fatalf("index path = %q", rel)
	}
	in := []models.ProjectFile{{Path: "a?b", Size: 3, File: "spaces/s/files/a_b"}, {Path: "big", Size: 9}}
	if err := WriteProjectFileIndex(context.Background(), root, rel, in); err != nil {
		t.Fatal(err)
	}
	idx, err := LoadProjectFileIndex(root, rel)
	if err != nil || len(idx.Files) != 2 || idx.Files[0] != in[0] || idx.Version != indexVersion {
		t.Fatalf("index = %+v, %v", idx, err)
	}
}

func TestSaveFileKeepsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix modes on Windows")
	}
	root, dir := openTestRoot(t)
	save := func() {
		t.Helper()
		if _, err := SaveFile(context.Background(), root, "f.txt", func(w io.Writer) (int64, error) {
			n, err := io.WriteString(w, "data")
			return int64(n), err
		}); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if err := os.Chmod(filepath.Join(dir, "f.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	save()
	info, err := os.Stat(filepath.Join(dir, "f.txt"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode after replace = %v, %v", info.Mode(), err)
	}
}

func assertOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(names, ",") {
		t.Errorf("files = %v, want %v", got, names)
	}
}

// macOS treats NFC and NFD spellings, and Unicode case variants, as the same
// file name, so such names must never map to the same local path.
func TestProjectFilePathsSeparatesUnicodeVariants(t *testing.T) {
	files := []models.ProjectFile{
		{Path: "caf\u00e9.pdf"},  // NFC
		{Path: "cafe\u0301.pdf"}, // NFD
		{Path: "\u00c9t\u00e9.md"},
		{Path: "\u00e9t\u00e9.md"},
		{Path: "plain.txt"},
	}
	got := ProjectFilePaths(files)
	keys := make(map[string]string)
	for i, p := range got {
		k := collisionKey(p)
		if prev, ok := keys[k]; ok {
			t.Errorf("%q and %q share collision key %q", prev, p, k)
		}
		keys[k] = p
		if i == 4 && p != "plain.txt" {
			t.Errorf("ASCII name changed: %q", p)
		}
	}
	// Paths are claimed in byte order, so the NFD spelling keeps its name.
	if got[1] != "cafe\u0301.pdf" || !strings.HasPrefix(got[0], "caf\u00e9-") {
		t.Errorf("paths = %q", got[:2])
	}
}

func TestCollisionKey(t *testing.T) {
	for _, tt := range []struct{ a, b string }{
		{"Docs/A.txt", "docs/a.txt"},
		{"caf\u00e9", "cafe\u0301"},
		{"\u00c9", "\u00e9"},
		{"x/\u0301", "x/?"},
	} {
		if collisionKey(tt.a) != collisionKey(tt.b) {
			t.Errorf("collisionKey(%q) = %q, collisionKey(%q) = %q, want equal", tt.a, collisionKey(tt.a), tt.b, collisionKey(tt.b))
		}
	}
	if collisionKey("a/b") == collisionKey("a_b") {
		t.Error("separator folded away")
	}
}

func TestSafeComponentReplacesC1AndBidiControls(t *testing.T) {
	got := safeComponent("a\u009b2Jb\u202egnp.exe")
	if got != "a_2Jb_gnp.exe" {
		t.Errorf("safeComponent = %q", got)
	}
}

// A hard link stands in for names a file system resolves to one file (case,
// Unicode normalization): os.SameFile sees both the same way, on every OS.
func TestPlacerSeparatesPathsThatAreOneFile(t *testing.T) {
	root, dir := openTestRoot(t)
	p := NewPlacer(root, "")

	// Not on disk yet: nothing to compare, so nothing is taken.
	p.Use(p.Place("d/A.txt", "a"))
	if p.Taken("d/B.txt", "b") || p.Place("d/B.txt", "b") != "d/B.txt" {
		t.Fatal("a path that does not exist must not be taken")
	}

	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d", "A.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "d", "A.txt"), filepath.Join(dir, "d", "B.txt")); err != nil {
		t.Skipf("hard links not supported: %v", err)
	}
	if p.Taken("d/B.txt", "b") {
		t.Fatal("A.txt was used before it existed; Use must be called again after writing")
	}
	p.Use("d/A.txt")
	if p.Taken("d/A.txt", "a") || !p.Taken("d/B.txt", "b") {
		t.Fatal("B.txt is the same file as the used A.txt")
	}
	placed := p.Place("d/B.txt", "b")
	if !strings.HasPrefix(placed, "d/B-") || !strings.HasSuffix(placed, ".txt") || placed != p.Place("d/B.txt", "b") {
		t.Fatalf("Place = %q, want a stable suffixed name in d/", placed)
	}

	got := p.Overlapping([]string{"d/A.txt", "d/B.txt", "d/other.txt", "", "../escape"}, []string{"d/B.txt"})
	if want := []bool{true, true, false, false, false}; !slices.Equal(got, want) {
		t.Errorf("Overlapping = %v, want %v", got, want)
	}
}

// A path placed for one item is never handed to another, also when it is
// the suffix Place would otherwise pick and nothing exists there yet.
func TestPlacerNeverSharesAPlacedPath(t *testing.T) {
	root, dir := openTestRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "A.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "A.txt"), filepath.Join(dir, "B.txt")); err != nil {
		t.Skipf("hard links not supported: %v", err)
	}
	literal := withSuffix("B.txt", hashSuffix("b#0"))
	p := NewPlacer(root, "")
	p.Use(p.Place("A.txt", "a"))
	p.Use(p.Place(literal, "literal"))
	got := p.Place("B.txt", "b")
	if got == literal || got == "B.txt" {
		t.Fatalf("Place = %q, want a path of its own", got)
	}
	if !p.Taken(literal, "b") || p.Taken(literal, "literal") {
		t.Error("the literal path belongs to its own item only")
	}
}

// A folder on the way that is a file on disk (or reserved for one) moves
// aside with every file in it; base itself never moves.
func TestPlacerMovesFoldersThatAreFiles(t *testing.T) {
	root, dir := openTestRoot(t)
	if err := os.MkdirAll(filepath.Join(dir, "base"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base", "x"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewPlacer(root, "base")
	p.Use(p.Place("base/x", "x"))
	if !p.Taken("base/x/y.txt", "y") {
		t.Fatal("base/x is a file")
	}
	y := p.Place("base/x/y.txt", "y")
	z := p.Place("base/x/z.txt", "z")
	if !strings.HasPrefix(y, "base/x-") || path.Dir(y) != path.Dir(z) || path.Base(y) != "y.txt" {
		t.Fatalf("Place = %q, %q; want both in one moved folder", y, z)
	}

	p.Place("base/r", "r") // reserved, not written yet
	if got := p.Place("base/r/s.txt", "s"); !strings.HasPrefix(got, "base/r-") {
		t.Errorf("Place = %q, want the folder moved off a reserved file", got)
	}

	if err := os.WriteFile(filepath.Join(dir, "top"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := NewPlacer(root, "top").Place("top/a.txt", "a"); got != "top/a.txt" {
		t.Errorf("Place = %q, base must never move", got)
	}
}

// Use after a write must drop the replaced file: a name for the old file is
// no longer taken, and no stale group entry is left behind.
func TestPlacerUseTracksReplacedFiles(t *testing.T) {
	root, dir := openTestRoot(t)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "old")
	if err := os.Link(filepath.Join(dir, "a.txt"), filepath.Join(dir, "old-link.txt")); err != nil {
		t.Skipf("hard links not supported: %v", err)
	}
	p := NewPlacer(root, "")
	p.Use(p.Place("a.txt", "a"))
	if !p.Taken("old-link.txt", "x") {
		t.Fatal("old-link.txt is the used a.txt")
	}
	write("new.tmp", "longer")
	if err := root.Rename("new.tmp", "a.txt"); err != nil {
		t.Fatal(err)
	}
	p.Use("a.txt")
	if p.Taken("old-link.txt", "x") {
		t.Error("a.txt was replaced; its old file must not count as used")
	}
	if n := len(p.used); n != 1 || len(p.byKey) != 1 {
		t.Errorf("used = %d paths in %d groups, want 1 in 1", n, len(p.byKey))
	}
	p.Use("missing.txt")
	write("gone.txt", "x")
	p.Use("gone.txt")
	if err := root.Remove("gone.txt"); err != nil {
		t.Fatal(err)
	}
	p.Use("gone.txt")
	if len(p.used) != 1 || len(p.byKey) != 1 {
		t.Errorf("used = %v, groups = %v; want only a.txt", p.used, p.byKey)
	}
}

// BenchmarkPlacer places a space at the 10,000-file project limit.
func BenchmarkPlacer(b *testing.B) {
	dir := b.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = root.Close() })
	const n = 10000
	rels := make([]string, n)
	for i := range rels {
		rels[i] = fmt.Sprintf("f%05d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, rels[i]), make([]byte, i%5000), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		p := NewPlacer(root, "")
		for _, rel := range rels {
			p.Use(p.Place(rel, rel))
		}
	}
}
