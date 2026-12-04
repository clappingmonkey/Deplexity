//go:build unix

package export

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// withUmask runs fn with the process umask set to mask. The umask is
// process-wide, so these tests must not run in parallel.
func withUmask(t *testing.T, mask int, fn func()) {
	t.Helper()
	old := syscall.Umask(mask)
	defer syscall.Umask(old)
	fn()
}

func writeString(t *testing.T, path, data string) {
	t.Helper()
	if err := writeFileAtomic(context.Background(), path, func(w io.Writer) error {
		_, err := io.WriteString(w, data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func perm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestWriteFileAtomicNewFileFollowsUmask(t *testing.T) {
	for _, tc := range []struct {
		umask int
		want  os.FileMode
	}{
		{0o022, 0o644},
		{0o077, 0o600},
		{0o027, 0o640},
	} {
		path := filepath.Join(t.TempDir(), "thread.md")
		withUmask(t, tc.umask, func() { writeString(t, path, "x") })
		if got := perm(t, path); got != tc.want {
			t.Errorf("umask %04o: mode = %04o, want %04o", tc.umask, got, tc.want)
		}
	}
}

func TestCreateReplacementTempIsNeverWiderThanTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "thread.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Record the mode the temp file is created with, before any chmod.
	var created []fs.FileMode
	orig := openTemp
	openTemp = func(name string, flag int, mode fs.FileMode) (*os.File, error) {
		created = append(created, mode)
		return orig(name, flag, mode)
	}
	t.Cleanup(func() { openTemp = orig })
	withUmask(t, 0o022, func() {
		f, err := CreateReplacement(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
		if len(created) != 1 || created[0] != 0o600 {
			t.Errorf("temp file created with %v, want [0600]", created)
		}
		if got := perm(t, f.Name()); got != 0o600 {
			t.Errorf("temp file mode = %04o, want 0600", got)
		}
	})
}

func TestWriteFileAtomicKeepsExistingMode(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
		path := filepath.Join(t.TempDir(), "thread.json")
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		withUmask(t, 0o022, func() { writeString(t, path, "new") })
		if got := perm(t, path); got != mode {
			t.Errorf("mode = %04o after rewrite, want the user's %04o", got, mode)
		}
		if data, _ := os.ReadFile(path); string(data) != "new" {
			t.Errorf("content = %q, want new", data)
		}
	}
}

func TestWriteFileAtomicSymlinkTargetModeIsNotCopied(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o666); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "skill.md")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	withUmask(t, 0o077, func() { writeString(t, link, "x") })
	if got := perm(t, link); got != 0o600 {
		t.Errorf("mode = %04o, want 0600 from the umask, not the symlink target's", got)
	}
	if data, _ := os.ReadFile(target); string(data) != "keep" {
		t.Errorf("symlink target changed to %q", data)
	}
}

func TestPrepareOutputDirCreatesPrivateFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "parent", "export")
	withUmask(t, 0o022, func() {
		warning, err := PrepareOutputDir(dir)
		if err != nil || warning != "" {
			t.Fatalf("PrepareOutputDir = %q, %v", warning, err)
		}
	})
	if got := perm(t, dir); got != 0o700 {
		t.Errorf("output folder mode = %04o, want 0700", got)
	}
	if got := perm(t, filepath.Dir(dir)); got != 0o755 {
		t.Errorf("parent mode = %04o, want 0755", got)
	}
}

func TestPrepareOutputDirTrailingSeparatorStillPrivate(t *testing.T) {
	for _, suffix := range []string{"/", "/."} {
		dir := filepath.Join(t.TempDir(), "export")
		withUmask(t, 0o022, func() {
			if _, err := PrepareOutputDir(dir + suffix); err != nil {
				t.Fatal(err)
			}
		})
		if got := perm(t, dir); got != 0o700 {
			t.Errorf("%q: output folder mode = %04o, want 0700", suffix, got)
		}
	}
}

func TestPrepareOutputDirLeavesExistingFolder(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		warn bool
	}{
		{0o700, false},
		{0o750, true},
		{0o755, true},
	} {
		dir := t.TempDir()
		if err := os.Chmod(dir, tc.mode); err != nil {
			t.Fatal(err)
		}
		warning, err := PrepareOutputDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if (warning != "") != tc.warn {
			t.Errorf("mode %04o: warning = %q, want warning %v", tc.mode, warning, tc.warn)
		}
		if tc.warn && !strings.Contains(warning, "chmod 700") {
			t.Errorf("warning %q does not say how to fix it", warning)
		}
		if got := perm(t, dir); got != tc.mode {
			t.Errorf("mode changed to %04o, want %04o left as is", got, tc.mode)
		}
	}
}

func TestPrepareOutputDirRejectsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareOutputDir(path); err == nil {
		t.Fatal("PrepareOutputDir accepted a regular file")
	}
}
