package export

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/clappingmonkey/deplexity/internal/models"
)

const (
	// ArtifactIndexFile is the artifact index, relative to the export folder.
	ArtifactIndexFile = "artifacts/index.json"

	// indexVersion is the format version of the file and artifact indexes.
	indexVersion = 1

	// maxComponentLength caps one path component in bytes. Most file
	// systems allow 255; the rest leaves room for the temp file prefix and
	// suffix used while downloading.
	maxComponentLength = 200
)

// windowsDeviceNames are reserved on Windows, with or without an extension.
var windowsDeviceNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true, "conin$": true, "conout$": true,
	"com0": true, "com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"com¹": true, "com²": true, "com³": true,
	"lpt0": true, "lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	"lpt¹": true, "lpt²": true, "lpt³": true,
}

// safeComponent turns one name from the API into a file or folder name that
// is valid on Windows, macOS and Linux. Unlike sanitizeFilename it keeps
// letter case, spaces and non-ASCII letters, and only replaces what a file
// system would reject or misread: separators, characters Windows forbids,
// control characters, trailing dots and spaces, "." and "..", and device
// names. Long names are cut at a character boundary, keeping a short
// extension.
func safeComponent(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(name, " ")
	name = strings.TrimRight(name, ". ")
	if name == "" {
		return "_"
	}
	// Cutting can expose a device name ("CON   …X.txt" → "CON.txt"), so
	// check after it. The prefix keeps the name within 255 bytes.
	name = truncateComponent(name, maxComponentLength)
	if prefix, _, _ := strings.Cut(name, "."); windowsDeviceNames[strings.ToLower(strings.TrimRight(prefix, " "))] {
		name = "_" + name
	}
	return name
}

// truncateComponent cuts name to at most limit bytes at a character
// boundary, keeping an extension of up to 16 bytes.
func truncateComponent(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > 16 || len(ext) == len(name) {
		ext = ""
	}
	base := name[:len(name)-len(ext)]
	cut := limit - len(ext)
	for cut > 0 && !utf8.RuneStart(base[cut]) {
		cut--
	}
	base = strings.TrimRight(base[:cut], ". ")
	if base == "" {
		base = "_"
	}
	return base + ext
}

// withSuffix inserts "-suffix" before the extension of name, keeping the
// result within maxComponentLength.
func withSuffix(name, suffix string) string {
	ext := path.Ext(name)
	if len(ext) > 16 || len(ext) == len(name) {
		ext = ""
	}
	base := strings.TrimSuffix(name, ext)
	extra := "-" + suffix + ext
	return truncateComponent(base, maxComponentLength-len(extra)) + extra
}

// hashSuffix is a short, stable fragment of the SHA-256 of s.
func hashSuffix(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:4])
}

// SpaceFileDirs returns, per space, the folder its project files are saved
// in, relative to the export folder with forward slashes
// ("spaces/<space>/files"). It uses the same space folder names as every
// exporter.
func SpaceFileDirs(spaces []models.Space) []string {
	dirs := spaceDirNames(spaces)
	for i := range dirs {
		dirs[i] = path.Join("spaces", dirs[i], "files")
	}
	return dirs
}

// collisionKey is equal for two paths that one file system may treat as the
// same file. ASCII is compared case-insensitively. Any other character,
// together with the combining marks after it, counts as one wildcard, so
// names that differ only in Unicode case or normalization (NFC "é" vs NFD
// "e" + U+0301 on macOS) are never written over each other. Unrelated
// non-ASCII names may share a key too; that only adds a suffix.
func collisionKey(p string) string {
	key := make([]byte, 0, len(p))
	for i, r := range p {
		switch {
		case unicode.In(r, unicode.Mn, unicode.Me):
			// Fold the mark into the character before it.
			if n := len(key); n > 0 && key[n-1] != '/' {
				key[n-1] = '?'
			} else {
				key = append(key, '?')
			}
		case r < utf8.RuneSelf:
			c := p[i]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			key = append(key, c)
		default:
			key = append(key, '?')
		}
	}
	return string(key)
}

// ProjectFilePaths returns, per file, where it is saved relative to the
// space's files folder, with forward slashes. Folder structure, letter case
// and names are kept; each component goes through safeComponent. Two paths
// that would end up the same on a case-insensitive file system, or a file
// whose name matches a folder, get a suffix derived from the original path,
// so no file is ever written over another.
func ProjectFilePaths(files []models.ProjectFile) []string {
	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(files[a].Path, files[b].Path) })

	out := make([]string, len(files))
	used := make(map[string]bool)     // collisionKey of local paths of files and folders
	dirs := map[string]string{"": ""} // original folder path -> local folder path
	claim := func(parent, name, original string) string {
		local := path.Join(parent, name)
		for n := 1; used[collisionKey(local)]; n++ {
			suffix := hashSuffix(original)
			if n > 1 {
				suffix += fmt.Sprintf("-%d", n)
			}
			local = path.Join(parent, withSuffix(name, suffix))
		}
		used[collisionKey(local)] = true
		return local
	}
	var localDir func(original string) string
	localDir = func(original string) string {
		if local, ok := dirs[original]; ok {
			return local
		}
		parentOriginal, name := splitAPIPath(original)
		local := claim(localDir(parentOriginal), safeComponent(name), original)
		dirs[original] = local
		return local
	}

	for _, i := range order {
		parent, name := splitAPIPath(cleanAPIPath(files[i].Path))
		out[i] = claim(localDir(parent), safeComponent(name), files[i].Path)
	}
	return out
}

// cleanAPIPath splits an API path on both separators and drops empty, "."
// and ".." components, so nothing in it can point outside the files folder.
// safeComponent and os.Root enforce the same again.
func cleanAPIPath(p string) string {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
	kept := parts[:0]
	for _, part := range parts {
		if part != "." && part != ".." {
			kept = append(kept, part)
		}
	}
	if len(kept) == 0 {
		return "_"
	}
	return strings.Join(kept, "/")
}

func splitAPIPath(p string) (dir, name string) {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "", p
	}
	return p[:i], p[i+1:]
}

// ArtifactPaths returns, per artifact, where its file is saved relative to
// the export folder: "artifacts/<type>/<date>-<name>". Artifacts whose names
// would collide (case-insensitively) all get a short ID suffix, so the name
// of each does not depend on listing order.
func ArtifactPaths(artifacts []models.Artifact) []string {
	out := make([]string, len(artifacts))
	counts := make(map[string]int, len(artifacts))
	for i := range artifacts {
		out[i] = artifactBasePath(&artifacts[i])
		counts[collisionKey(out[i])]++
	}
	used := make(map[string]bool, len(artifacts))
	for i := range artifacts {
		p := out[i]
		dir, name := path.Split(p)
		if counts[collisionKey(p)] > 1 {
			p = dir + withSuffix(name, shortID(artifacts[i].ID))
		}
		for n := 2; used[collisionKey(p)]; n++ {
			p = dir + withSuffix(name, fmt.Sprintf("%s-%d", hashSuffix(artifacts[i].ID), n))
		}
		used[collisionKey(p)] = true
		out[i] = p
	}
	return out
}

func artifactBasePath(a *models.Artifact) string {
	typeDir := sanitizeFilename(strings.ToLower(a.Type))
	date := "undated"
	if !a.CreatedAt.IsZero() {
		date = a.CreatedAt.UTC().Format("2006-01-02")
	}
	name := a.Filename
	if name == "" {
		name = a.Caption
	}
	if name == "" {
		name = a.ID
	}
	return path.Join("artifacts", typeDir, safeComponent(date+"-"+path.Base(strings.ReplaceAll(name, `\`, "/"))))
}

// maxPlaceAttempts bounds the suffixes Place tries for one path.
const maxPlaceAttempts = 100

// Placer keeps two items of one run from landing on the same file. Names
// that differ as text can still be one file on disk: case-insensitive
// volumes, APFS normalization (NFC/NFD) and full case folding (ß/ss, see
// CERT VU#604762), NTFS case tables, network shares. Rather than model each
// file system's rules, Placer asks the file system, like git does for
// colliding checkouts: a path that resolves to a file already used in this
// run by another item (os.SameFile) is taken and gets a suffix. Each placed
// path is also reserved for its item by name, so a generated suffix never
// lands on a path another item uses, and a folder that resolves to a file
// is moved aside too. collisionKey stays as a cheap first pass that keeps
// the names stable.
type Placer struct {
	root  *os.Root
	base  string            // folders at or above base are never moved
	owner map[string]string // placed path -> item ID
	used  map[string]fs.FileInfo
	byKey map[fileKey][]string // used paths grouped by fileKey
}

// fileKey groups FileInfos that could be the same file, so os.SameFile runs
// only within a group rather than against every used path. Two names for
// one regular file report the same size and modification time; folders
// change both as entries are added, so all non-regular entries share one
// group.
type fileKey struct {
	size  int64
	mtime int64
}

func keyOf(info fs.FileInfo) fileKey {
	if !info.Mode().IsRegular() {
		return fileKey{size: -1}
	}
	return fileKey{size: info.Size(), mtime: info.ModTime().UnixNano()}
}

// NewPlacer returns a Placer for paths relative to root. Only folders below
// base (forward slashes, relative to root) are moved aside, so the folder
// the indexes and Markdown links point to stays put.
func NewPlacer(root *os.Root, base string) *Placer {
	return &Placer{
		root:  root,
		base:  strings.TrimSuffix(base, "/"),
		owner: make(map[string]string),
		used:  make(map[string]fs.FileInfo),
		byKey: make(map[fileKey][]string),
	}
}

// Taken reports whether item id cannot be written at rel: a folder below
// base on the way is not a folder (or is reserved for a file), or the file
// itself is Taken (see fileTaken).
func (p *Placer) Taken(rel, id string) bool {
	for d := path.Dir(rel); p.movable(d); d = path.Dir(d) {
		if p.dirBlocked(d) {
			return true
		}
	}
	return p.fileTaken(rel, id)
}

// below returns dir relative to base, and whether dir is below base.
func (p *Placer) below(dir string) (string, bool) {
	if p.base == "" || p.base == "." {
		return dir, dir != "" && dir != "." && dir != "/"
	}
	return strings.CutPrefix(dir, p.base+"/")
}

func (p *Placer) movable(dir string) bool {
	_, ok := p.below(dir)
	return ok
}

// fileTaken reports whether rel is reserved for another item, is a folder,
// or resolves to a file this run uses under a path of another item.
func (p *Placer) fileTaken(rel, id string) bool {
	if o, ok := p.owner[rel]; ok && o != id {
		return true
	}
	info, err := lstatIn(p.root, rel)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return true
	}
	for _, other := range p.byKey[keyOf(info)] {
		if other != rel && p.owner[other] != id && os.SameFile(info, p.used[other]) {
			return true
		}
	}
	return false
}

// dirBlocked reports whether a file is reserved at d or d exists and is not
// a folder (it may resolve to a file under another spelling).
func (p *Placer) dirBlocked(d string) bool {
	if _, ok := p.owner[d]; ok {
		return true
	}
	info, err := lstatIn(p.root, d)
	return err == nil && !info.IsDir()
}

// Place reserves a path for item id and returns it: rel, with each blocked
// folder below base and then the file name given a stable suffix until
// nothing is Taken. Folder suffixes derive from the folder's own path, so
// all files of one folder move together; name suffixes derive from id. The
// same disk state gives the same path on the next run.
func (p *Placer) Place(rel, id string) string {
	dir, name := path.Split(rel)
	dir = p.placeDir(strings.TrimSuffix(dir, "/"))
	candidate := path.Join(dir, name)
	for i := 0; i < maxPlaceAttempts && p.fileTaken(candidate, id); i++ {
		candidate = path.Join(dir, withSuffix(name, hashSuffix(fmt.Sprintf("%s#%d", id, i))))
	}
	p.owner[candidate] = id
	return candidate
}

// placeDir moves each blocked folder of dir below base aside.
func (p *Placer) placeDir(dir string) string {
	rest, ok := p.below(dir)
	if !ok {
		return dir
	}
	placed, original := strings.TrimPrefix(p.base, "."), strings.TrimPrefix(p.base, ".")
	for _, comp := range strings.Split(rest, "/") {
		original = path.Join(original, comp)
		candidate := path.Join(placed, comp)
		for i := 0; i < maxPlaceAttempts && p.dirBlocked(candidate); i++ {
			candidate = path.Join(placed, comp+"-"+hashSuffix(fmt.Sprintf("%s#%d", original, i)))
		}
		placed = candidate
	}
	return placed
}

// Use records the file now at rel as used by this run, also before it is
// written, so a later item is placed elsewhere. Call it again after
// writing: a rename gives the path a new file.
func (p *Placer) Use(rel string) {
	if old, ok := p.used[rel]; ok {
		k := keyOf(old)
		p.byKey[k] = slices.DeleteFunc(p.byKey[k], func(s string) bool { return s == rel })
		if len(p.byKey[k]) == 0 {
			delete(p.byKey, k)
		}
		delete(p.used, rel)
	}
	if info, err := lstatIn(p.root, rel); err == nil {
		p.used[rel] = info
		k := keyOf(info)
		p.byKey[k] = append(p.byKey[k], rel)
	}
}

// Overlapping reports, per path in files, whether it is one of targets or
// resolves on disk to the same file as one of them. Empty paths and paths
// that do not exist (or that root refuses) never overlap by file.
func (p *Placer) Overlapping(files, targets []string) []bool {
	names := make(map[string]bool, len(targets))
	infos := make(map[fileKey][]fs.FileInfo)
	for _, t := range targets {
		names[t] = true
		if info, err := lstatIn(p.root, t); err == nil {
			infos[keyOf(info)] = append(infos[keyOf(info)], info)
		}
	}
	out := make([]bool, len(files))
	for i, f := range files {
		switch {
		case f == "":
		case names[f]:
			out[i] = true
		case len(infos) > 0:
			info, err := lstatIn(p.root, f)
			if err != nil {
				continue
			}
			out[i] = slices.ContainsFunc(infos[keyOf(info)], func(t fs.FileInfo) bool { return os.SameFile(info, t) })
		}
	}
	return out
}

// FileUpToDate reports whether rel (forward slashes, relative to root) is
// already a regular file of the given size. A symlink never counts.
func FileUpToDate(root *os.Root, rel string, size int64) bool {
	info, err := lstatIn(root, rel)
	return err == nil && info.Mode().IsRegular() && info.Size() == size
}

// SaveFile downloads a file to rel (forward slashes, relative to root)
// through write, which must stream the file into w and return its size. The
// file is published atomically: it is written to a temp file next to the
// target, synced and renamed, so an interrupted or failed download never
// leaves a partial file under the final name. All access goes through root,
// so rel cannot reach outside the export folder even through a symlink.
func SaveFile(ctx context.Context, root *os.Root, rel string, write func(io.Writer) (int64, error)) (int64, error) {
	dir, name := path.Split(rel)
	if dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return 0, fmt.Errorf("could not create folder: %w", err)
		}
	}
	// Like CreateReplacement: a replaced regular file keeps its mode, and
	// the temp file is never wider than it, even while it is written.
	perm, keep := existingRootMode(root, rel)
	if !keep {
		perm = 0o666
	}
	tmp := path.Join(dir, "."+name+".tmp-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, fmt.Errorf("could not create temp file: %w", err)
	}
	if err := keepMode(f, perm, keep); err != nil {
		_ = f.Close()
		_ = root.Remove(tmp)
		return 0, fmt.Errorf("could not set file mode: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = f.Close()
			_ = root.Remove(tmp)
		}
	}()

	n, err := write(f)
	if err != nil {
		return n, err
	}
	if err := f.Sync(); err != nil {
		return n, fmt.Errorf("could not sync file: %w", err)
	}
	if err := f.Close(); err != nil {
		return n, fmt.Errorf("could not close file: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return n, err
	}
	if err := root.Rename(tmp, rel); err != nil {
		return n, fmt.Errorf("could not save file: %w", err)
	}
	published = true
	syncRootDir(root, dir)
	return n, nil
}

// syncRootDir makes a rename durable where the platform supports it. It is
// best effort, like syncDir.
func syncRootDir(root *os.Root, dir string) {
	if dir == "" {
		dir = "."
	}
	d, err := root.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// existingRootMode is existingMode for a path inside root.
func existingRootMode(root *os.Root, rel string) (fs.FileMode, bool) {
	if runtime.GOOS == "windows" {
		return 0, false
	}
	info, err := root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() {
		return 0, false
	}
	return info.Mode().Perm(), true
}

// ArtifactIndex is the content of artifacts/index.json.
type ArtifactIndex struct {
	Version   int               `json:"version"`
	Artifacts []models.Artifact `json:"artifacts"`
}

// ProjectFileIndex is the content of spaces/<space>/files.json. It records
// which original path each saved file belongs to, so a file is reused only
// by the path it was downloaded for, even when names that clean up to the
// same local name come and go between runs.
type ProjectFileIndex struct {
	Version int                  `json:"version"`
	Files   []models.ProjectFile `json:"files"`
}

// ProjectFileIndexPath returns the index file of a space's files folder, as
// returned by SpaceFileDirs.
func ProjectFileIndexPath(filesDir string) string {
	return filesDir + ".json"
}

// LoadArtifactIndex reads the artifact index of an earlier export. A missing
// index is not an error.
func LoadArtifactIndex(root *os.Root) (*ArtifactIndex, error) {
	var idx ArtifactIndex
	if err := loadIndex(root, ArtifactIndexFile, &idx); err != nil {
		return nil, err
	}
	return &idx, nil
}

// WriteArtifactIndex writes artifacts/index.json atomically inside root.
func WriteArtifactIndex(ctx context.Context, root *os.Root, artifacts []models.Artifact) error {
	if artifacts == nil {
		artifacts = []models.Artifact{}
	}
	return writeIndex(ctx, root, ArtifactIndexFile, ArtifactIndex{Version: indexVersion, Artifacts: artifacts})
}

// LoadProjectFileIndex reads the project file index at rel. A missing index
// is not an error.
func LoadProjectFileIndex(root *os.Root, rel string) (*ProjectFileIndex, error) {
	var idx ProjectFileIndex
	if err := loadIndex(root, rel, &idx); err != nil {
		return nil, err
	}
	return &idx, nil
}

// WriteProjectFileIndex writes the project file index at rel atomically.
func WriteProjectFileIndex(ctx context.Context, root *os.Root, rel string, files []models.ProjectFile) error {
	if files == nil {
		files = []models.ProjectFile{}
	}
	return writeIndex(ctx, root, rel, ProjectFileIndex{Version: indexVersion, Files: files})
}

// lstatIn is root.Lstat; a nil root stands for an output folder that does
// not exist yet (a dry run never creates it), where nothing exists.
func lstatIn(root *os.Root, rel string) (fs.FileInfo, error) {
	if root == nil {
		return nil, fs.ErrNotExist
	}
	return root.Lstat(rel)
}

func loadIndex(root *os.Root, rel string, dest any) error {
	if root == nil {
		return nil
	}
	data, err := root.ReadFile(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not read %s: %w", rel, err)
	}
	if err := json.Unmarshal(data, dest); err != nil {
		return fmt.Errorf("could not parse %s: %w", rel, err)
	}
	return nil
}

func writeIndex(ctx context.Context, root *os.Root, rel string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = SaveFile(ctx, root, rel, func(w io.Writer) (int64, error) {
		n, err := w.Write(append(data, '\n'))
		return int64(n), err
	})
	if err != nil {
		return fmt.Errorf("could not write %s: %w", rel, err)
	}
	return nil
}
