package export

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/clappingmonkey/deplexity/internal/models"
)

// spaceThreadFiles are the files the exporters write into a thread's copy
// inside a space folder.
var spaceThreadFiles = map[string]bool{
	"thread.json":  true,
	"sources.json": true,
	"thread.md":    true,
	"thread.pdf":   true,
}

// threadCopyName matches the whole shape threadDirName builds, after
// lowercasing: a sanitized readable part, the short UUID prefix (1-8 chars),
// then the UUID's sha256. isThreadCopyName also checks ASCII and length, so a
// folder the exporters could not have made is never pruned.
var threadCopyName = regexp.MustCompile(`^[a-z0-9._-]+-[a-z0-9._-]{1,8}-[0-9a-f]{64}$`)

// isThreadCopyName reports whether name could come from threadDirName. The
// case may differ: a case-insensitive filesystem keeps a folder's old case.
func isThreadCopyName(name string) bool {
	if len(name) > maxFilenameLength {
		return false
	}
	for i := range len(name) {
		if name[i] >= utf8.RuneSelf {
			return false
		}
	}
	lower := strings.ToLower(name)
	if !threadCopyName.MatchString(lower) {
		return false
	}
	// The short UUID prefix may itself hold dashes, so try every split
	// between "<readable>-<prefix>" and accept one that threadDirName
	// could have produced.
	head := lower[:len(lower)-65]
	for i := range len(head) {
		if head[i] == '-' && canonicalReadable(head[:i]) && canonicalPrefix(head[i+1:]) {
			return true
		}
	}
	return false
}

// canonicalReadable reports whether s is a readable part threadDirName
// writes: sanitizeFilename output (no leading, trailing or doubled dash),
// possibly cut and right-trimmed, and never "." or "..", which become
// "thread".
func canonicalReadable(s string) bool {
	return s != "" && s != "." && s != ".." &&
		s[0] != '-' && s[len(s)-1] != '-' && !strings.Contains(s, "--")
}

// canonicalPrefix reports whether s is a UUID prefix spaceIdentitySuffix
// writes: sanitized, right-trimmed of ".-" unless cut at 8 characters, and
// never "unnamed", ".", or "..", which become "id".
func canonicalPrefix(s string) bool {
	if s == "" || len(s) > 8 || s[0] == '-' || strings.Contains(s, "--") {
		return false
	}
	if len(s) == 8 {
		return true
	}
	return s != "unnamed" && s[len(s)-1] != '-' && s[len(s)-1] != '.'
}

// exportTempFile matches exactly the temp files CreateReplacement leaves
// behind for the files above ("." + name + ".tmp-" + rand.Text()).
var exportTempFile = regexp.MustCompile(`^\.(thread\.json|sources\.json|thread\.md|thread\.pdf)\.tmp-[A-Z2-7]{26}$`)

// PruneSpaceThreads removes thread copies left in space folders by earlier
// exports: the thread has left that space, or was renamed and its copy was
// just written under the new folder name. refs must be the complete thread
// listing that space.ThreadUUIDs came from, and threads the details exported
// in this run.
//
// It is deliberately conservative:
//   - only the folders of the spaces passed in are looked at;
//   - a member thread whose detail was not exported this run keeps every
//     copy that carries its identity, so a failed fetch never loses one;
//   - names are compared case-insensitively, so a copy reached through a
//     differently cased folder on a case-insensitive filesystem is kept;
//   - a folder is removed only when its name carries a thread identity
//     suffix and it holds nothing but files the exporters write; files are
//     removed one by one, never recursively;
//   - everything goes through an os.Root at outputDir, and symlinked space
//     or threads folders are skipped, so nothing outside the export can be
//     reached.
//
// It returns how many copies were removed.
func PruneSpaceThreads(ctx context.Context, outputDir string, spaces []models.Space, refs []models.ThreadRef, threads []models.Thread) (int, error) {
	// Exporters build their paths with filepath.Join, which cleans
	// lexically; open the same folder ("link/../out" is "out" to them).
	root, err := os.OpenRoot(filepath.Clean(outputDir))
	if err != nil {
		return 0, fmt.Errorf("could not open output folder: %w", err)
	}
	defer func() { _ = root.Close() }()

	listed := make(map[string]string, len(refs))
	for _, ref := range refs {
		listed[ref.UUID] = ref.Slug
	}
	exported := make(map[string]string, len(threads))
	for _, thread := range threads {
		exported[thread.UUID] = thread.Slug
	}

	removed := 0
	spaceDirs := spaceDirNames(spaces)
	for i, space := range spaces {
		keep := spaceKeep{protected: map[string]bool{}, current: map[string][]string{}}
		for _, uuid := range space.ThreadUUIDs {
			hash := identityHash(threadDirName("", uuid))
			slug, ok := exported[uuid]
			if !ok {
				keep.protected[hash] = true
				continue
			}
			keep.current[hash] = append(keep.current[hash],
				strings.ToLower(threadDirName(slug, uuid)), strings.ToLower(threadDirName(listed[uuid], uuid)))
		}

		threadsDir := filepath.Join("spaces", spaceDirs[i], "threads")
		ok, err := realDirs(root, "spaces", filepath.Join("spaces", spaceDirs[i]), threadsDir)
		if err != nil {
			return removed, err
		}
		if !ok {
			continue
		}
		n, err := pruneThreadsDir(ctx, root, threadsDir, keep)
		removed += n
		if err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// realDirs reports whether every path exists as a real directory, not a
// symlink. A missing one is not an error.
func realDirs(root *os.Root, paths ...string) (bool, error) {
	for _, p := range paths {
		info, err := root.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("could not check %s: %w", p, err)
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	return true, nil
}

// identityHash returns the sha256 hex of the thread UUID that every name
// threadDirName builds ends with, lowercased.
func identityHash(name string) string {
	return strings.ToLower(name[max(0, len(name)-64):])
}

// spaceKeep says which thread copies of one space must stay. Both maps are
// keyed by identityHash; names are lowercased, because a case-insensitive
// filesystem reuses a folder whose case differs.
type spaceKeep struct {
	// protected marks members whose detail was not exported this run:
	// every copy of theirs stays.
	protected map[string]bool
	// current lists the folder names an exported member was just written
	// under.
	current map[string][]string
}

func pruneThreadsDir(ctx context.Context, root *os.Root, threadsDir string, keep spaceKeep) (int, error) {
	entries, err := readDir(root, threadsDir)
	if err != nil {
		return 0, err
	}
	dirs := make(map[string]string, len(entries)) // lowercased name -> name
	for _, entry := range entries {
		if entry.IsDir() {
			dirs[strings.ToLower(entry.Name())] = entry.Name()
		}
	}

	removed := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		name := entry.Name()
		if !entry.IsDir() || !isThreadCopyName(name) {
			continue
		}
		hash := identityHash(name)
		if keep.protected[hash] || slices.Contains(keep.current[hash], strings.ToLower(name)) {
			continue
		}
		// An old folder of a renamed member goes only once a current folder
		// has every file it has: a run with fewer formats, or a current
		// folder that is not a real directory, must not cost a copy.
		var current []string
		if names, member := keep.current[hash]; member {
			for _, n := range names {
				if d, ok := dirs[n]; ok && !slices.Contains(current, filepath.Join(threadsDir, d)) {
					current = append(current, filepath.Join(threadsDir, d))
				}
			}
			if len(current) == 0 {
				continue
			}
		}
		done, err := removeCopy(root, filepath.Join(threadsDir, name), current)
		if err != nil {
			return removed, err
		}
		if done {
			removed++
		}
	}
	return removed, nil
}

// removeCopy removes dir when it is a real directory holding only exporter
// files and, for a renamed member, every one of those files also exists in
// one of the current folders. It reports whether dir was removed.
func removeCopy(root *os.Root, dir string, current []string) (bool, error) {
	if ok, err := realDirs(root, dir); err != nil || !ok {
		return false, err
	}
	entries, err := readDir(root, dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || (!spaceThreadFiles[name] && !exportTempFile.MatchString(name)) {
			return false, nil
		}
		if current != nil && spaceThreadFiles[name] && !existsIn(root, current, name) {
			return false, nil
		}
	}
	for _, entry := range entries {
		if err := root.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("could not remove stale space copy %s: %w", dir, err)
		}
	}
	if err := root.Remove(dir); err != nil {
		// Something new appeared in it meanwhile: leave the folder.
		if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) || isNotEmpty(root, dir) {
			return false, nil
		}
		return false, fmt.Errorf("could not remove stale space copy %s: %w", dir, err)
	}
	return true, nil
}

func existsIn(root *os.Root, dirs []string, name string) bool {
	for _, dir := range dirs {
		if info, err := root.Lstat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func isNotEmpty(root *os.Root, dir string) bool {
	entries, err := readDir(root, dir)
	return err == nil && len(entries) > 0
}

func readDir(root *os.Root, dir string) ([]fs.DirEntry, error) {
	f, err := root.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("could not list %s: %w", dir, err)
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("could not list %s: %w", dir, err)
	}
	return entries, nil
}
