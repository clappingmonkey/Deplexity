package export

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/clappingmonkey/deplexity/internal/models"
)

var unsafeChars = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

const maxFilenameLength = 128

var windowsReservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// sanitizeFilename replaces characters unsafe for file/directory names.
func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	name = unsafeChars.ReplaceAllString(name, "-")
	name = strings.Trim(name, "-")

	// Collapse multiple dashes
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}

	if name == "" {
		name = "unnamed"
	}

	// Only ASCII is left, so cutting bytes never splits a character.
	if len(name) > maxFilenameLength {
		name = name[:maxFilenameLength]
	}

	return strings.ToLower(name)
}

// spaceDirNames returns a collision-free directory name for each space, keyed
// by slice index. The readable name is always suffixed with a stable fragment
// of the space UUID (or slug fallback), so case folding, punctuation removal,
// and truncation cannot make distinct spaces share a directory. All exporters
// use this helper so filesystem paths and Markdown links stay aligned.
func spaceDirNames(spaces []models.Space) []string {
	names := make([]string, len(spaces))
	used := make(map[string]bool, len(spaces))

	for i := range spaces {
		identity := spaces[i].UUID
		if identity == "" {
			identity = spaces[i].Slug
		}
		suffix := spaceIdentitySuffix(identity)
		base := sanitizeFilename(spaces[i].Name)
		if base == "" || base == "." || base == ".." {
			base = "space"
		}

		discriminator := ""
		for n := 1; ; n++ {
			maxBaseLength := maxFilenameLength - len(suffix) - len(discriminator) - 1
			trimmedBase := base
			if len(trimmedBase) > maxBaseLength {
				trimmedBase = strings.TrimRight(trimmedBase[:maxBaseLength], ".-")
			}
			name := trimmedBase + "-" + suffix + discriminator
			if !used[name] {
				used[name] = true
				names[i] = name
				break
			}
			discriminator = fmt.Sprintf("-%d", n+1)
		}
	}

	return names
}

// spaceIdentitySuffix combines a readable identity prefix with the full hash of
// the raw identity, so distinct identities remain stable regardless of ordering.
func spaceIdentitySuffix(identity string) string {
	if identity == "" {
		return "id"
	}
	sum := sha256.Sum256([]byte(identity))
	safe := strings.TrimRight(sanitizeFilename(identity), ".-")
	if safe == "" || safe == "." || safe == ".." || safe == "unnamed" {
		safe = "id"
	}
	if len(safe) > 8 {
		safe = safe[:8]
	}
	return safe + "-" + fmt.Sprintf("%x", sum[:])
}

// threadDirName returns a stable, collision-safe directory component. Slugs are
// readable metadata; the UUID hash remains the filesystem identity.
func threadDirName(slug, uuid string) string {
	baseValue := slug
	if baseValue == "" {
		baseValue = uuid
	}
	base := sanitizeFilename(baseValue)
	if base == "" || base == "." || base == ".." {
		base = "thread"
	}
	suffix := spaceIdentitySuffix(uuid)
	maxBaseLength := maxFilenameLength - len(suffix) - 1
	if len(base) > maxBaseLength {
		base = strings.TrimRight(base[:maxBaseLength], ".-")
	}
	if base == "" {
		base = "thread"
	}
	return base + "-" + suffix
}

// skillFilenames returns a collision-free ".md" filename for each skill, keyed
// by slice index. sanitizeFilename can map distinct skill names to the same
// base (e.g. "C++ Helper" and "C# Helper" both collapse to "c-helper"), which
// would otherwise cause one skill's body to silently overwrite another. When a
// base name repeats, a short suffix derived from the unique skill ID is
// appended. Both the JSON and Markdown exporters call this so they agree on the
// on-disk filename and the links pointing at it.
func skillFilenames(skills []models.Skill) []string {
	names := make([]string, len(skills))

	// Count how many skills map to each sanitized base name.
	counts := make(map[string]int, len(skills))
	for i := range skills {
		counts[sanitizeFilename(skills[i].Name)]++
	}

	used := make(map[string]bool, len(skills))
	for i := range skills {
		base := sanitizeFilename(skills[i].Name)
		name := base
		if counts[base] > 1 {
			name = base + "-" + shortID(skills[i].ID)
		}
		// Windows reserves device names such as "con" and "nul", even with
		// an extension. Thread and space directories always end in an
		// identity suffix, so only skill files can hit one. Checked after
		// the ID suffix, which comes after any dot in the name.
		if prefix, _, _ := strings.Cut(name, "."); windowsReservedNames[prefix] {
			name = "_" + name
		}
		// Final guard against any residual collision (e.g. empty IDs).
		for used[name] {
			name += "-x"
		}
		used[name] = true
		names[i] = name + ".md"
	}
	return names
}

// shortID returns a short, filesystem-safe ID fragment for disambiguating names.
// It falls back to a sanitized form when the ID is short or non-hex.
func shortID(id string) string {
	s := sanitizeFilename(id)
	if s == "unnamed" {
		return "id"
	}
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// writeSkillBodies writes each skill's SKILL.md body into baseDir/skills/,
// using collision-free names from skillFilenames. It returns, per skill, the
// forward-slash path relative to baseDir ("skills/<name>.md"), or "" when the
// skill has no fetched body. The skills/ folder is only created when needed.
// On error the paths of the bodies already written are still returned.
func writeSkillBodies(baseDir string, skills []models.Skill) ([]string, error) {
	filenames := skillFilenames(skills)
	files := make([]string, len(skills))
	var skillsDir string
	for i := range skills {
		if skills[i].Body == "" {
			continue
		}
		if skillsDir == "" {
			skillsDir = filepath.Join(baseDir, "skills")
			if err := os.MkdirAll(skillsDir, 0755); err != nil {
				return files, fmt.Errorf("could not create skills directory: %w", err)
			}
		}
		filename := filenames[i]
		if err := writeBytes(filepath.Join(skillsDir, filename), []byte(skills[i].Body)); err != nil {
			return files, fmt.Errorf("could not write skill body %s: %w", filename, err)
		}
		// path.Join keeps the stored path portable across operating systems.
		files[i] = path.Join("skills", filename)
	}
	return files, nil
}
