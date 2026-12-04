package export

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// CreateReplacement creates a hidden temp file next to path, to be renamed
// over it once complete. A new file gets 0666 minus the umask, like
// os.Create, so exports follow the user's normal file permissions. When path
// is already a regular file, the temp file takes its permission bits, so a
// chmod the user made survives re-exports. A symlink at path does not count:
// it is replaced, not followed.
// openTemp creates the temp file; tests swap it to see the creation mode.
var openTemp = os.OpenFile

func CreateReplacement(path string) (*os.File, error) {
	dir, base := filepath.Split(path)
	// Create the temp file no wider than the file it replaces, so a private
	// file is never readable by others while its new content is written.
	perm, keep := existingMode(path)
	if !keep {
		perm = 0o666
	}
	for range 100 {
		name := filepath.Join(dir, "."+base+".tmp-"+rand.Text())
		f, err := openTemp(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// The umask may have narrowed perm; restore the exact mode.
		if err := keepMode(f, perm, keep); err != nil {
			_ = f.Close()
			_ = os.Remove(name)
			return nil, err
		}
		return f, nil
	}
	return nil, fmt.Errorf("could not pick a free temp file name next to %s", path)
}

// existingMode returns the permission bits of the regular file at path.
// Windows only has a read-only bit, and a read-only target could not be
// replaced anyway, so it reports nothing there.
func existingMode(path string) (fs.FileMode, bool) {
	if runtime.GOOS == "windows" {
		return 0, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0, false
	}
	return info.Mode().Perm(), true
}

// keepMode sets f to perm when keep is set.
func keepMode(f *os.File, perm fs.FileMode, keep bool) error {
	if !keep {
		return nil
	}
	return f.Chmod(perm)
}

// writeFileAtomic writes a temp file next to path and renames it into place,
// so readers never see a half-written file, and a symlink at path is
// replaced instead of followed. Permissions follow CreateReplacement. ctx is
// checked right before the rename, so a canceled run publishes nothing.
func writeFileAtomic(ctx context.Context, path string, write func(io.Writer) error) error {
	tmp, err := CreateReplacement(path)
	if err != nil {
		return fmt.Errorf("could not create temp file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	// Best-effort cleanup if we return before the rename succeeds.
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()

	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("could not flush %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("could not close temp file for %s: %w", path, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("could not replace %s: %w", path, err)
	}
	tmpName = "" // rename succeeded; skip cleanup
	// Best effort: persist the rename itself. Windows cannot sync a
	// directory, and the file is already complete either way.
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// PrepareOutputDir creates the export folder private (0700) when it does not
// exist yet, so exported threads are not readable by other users whatever
// the files' own modes. An existing folder is left as it is; the returned
// warning is non-empty when other users can read or enter it.
func PrepareOutputDir(dir string) (warning string, err error) {
	// Clean first: for "out/" or "out/." filepath.Dir is the folder itself,
	// which MkdirAll would otherwise create 0755.
	dir = filepath.Clean(dir)
	_, err = os.Stat(dir)
	switch {
	case err == nil:
		return checkOutputDir(dir)
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("could not check output folder: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", fmt.Errorf("could not create output folder: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// Created by someone else in the meantime: check it like any
			// existing folder.
			return checkOutputDir(dir)
		}
		return "", fmt.Errorf("could not create output folder: %w", err)
	}
	return "", nil
}

// checkOutputDir validates an existing output folder and returns a warning
// when other users can read or enter it.
func checkOutputDir(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("could not check output folder: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("output path %s is not a directory", dir)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Sprintf("Warning: output folder %s is mode %04o, so other users on this machine can read the export. Run: chmod 700 %q to keep it private.",
			dir, info.Mode().Perm(), dir), nil
	}
	return "", nil
}
