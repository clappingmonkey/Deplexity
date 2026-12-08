package export

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/clappingmonkey/deplexity/internal/models"
)

// MarkdownExporter writes data as Markdown files.
type MarkdownExporter struct {
	OutputDir string
}

// ExportThread writes a single thread as a formatted Markdown file.
func (e *MarkdownExporter) ExportThread(thread *models.Thread) error {
	dir := e.threadDir(thread)
	return writeThreadMarkdown(dir, "../..", thread)
}

// writeThreadMarkdown writes a thread as Markdown into the given directory.
// toRoot is the relative path from that directory back to the export folder,
// used to link the thread's saved artifacts.
func writeThreadMarkdown(dir, toRoot string, thread *models.Thread) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create thread directory: %w", err)
	}

	var sb strings.Builder

	// Title
	title := thread.Title
	if title == "" {
		title = "Untitled Thread"
	}
	fmt.Fprintf(&sb, "# %s\n\n", markdownText(title))

	// Metadata
	fmt.Fprintf(&sb, "- **Thread ID:** %s\n", thread.UUID)
	if !thread.CreatedAt.IsZero() {
		fmt.Fprintf(&sb, "- **Created:** %s\n", thread.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	if !thread.UpdatedAt.IsZero() {
		fmt.Fprintf(&sb, "- **Updated:** %s\n", thread.UpdatedAt.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	if thread.SpaceUUID != "" {
		fmt.Fprintf(&sb, "- **Space:** %s\n", thread.SpaceUUID)
	}
	sb.WriteString("\n---\n\n")

	// Entries (Q&A pairs)
	for i, entry := range thread.Entries {
		if i > 0 {
			sb.WriteString("\n---\n\n")
		}

		// Question
		fmt.Fprintf(&sb, "## Q: %s\n\n", entry.Query)

		// Answer
		fmt.Fprintf(&sb, "%s\n\n", entry.Answer)

		// Sources
		if len(entry.Sources) > 0 {
			sb.WriteString("### Sources\n\n")
			for j, source := range entry.Sources {
				title := source.Title
				if title == "" {
					title = source.URL
				}
				fmt.Fprintf(&sb, "%d. %s", j+1, markdownLink(title, source.URL))
				if source.Snippet != "" {
					fmt.Fprintf(&sb, " — %s", markdownText(source.Snippet))
				}
				sb.WriteString("\n")
			}
			sb.WriteString("\n")
		}

		// Model info
		if entry.Model != "" {
			fmt.Fprintf(&sb, "*Model: %s*\n\n", entry.Model)
		}
	}

	if len(thread.Artifacts) > 0 && len(thread.Entries) > 0 {
		sb.WriteString("---\n\n")
	}
	writeArtifactList(&sb, toRoot, thread.Artifacts)

	path := filepath.Join(dir, "thread.md")
	if err := writeBytes(path, []byte(sb.String())); err != nil {
		return fmt.Errorf("could not write markdown file: %w", err)
	}

	return nil
}

// ExportSpaces writes a summary Markdown file for all spaces and copies thread markdown into each space folder.
func (e *MarkdownExporter) ExportSpaces(ctx context.Context, spaces []models.Space, threads []models.Thread) error {
	dir := filepath.Join(e.OutputDir, "spaces")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create spaces directory: %w", err)
	}

	var sb strings.Builder
	sb.WriteString("# Perplexity Spaces\n\n")
	spaceDirs := spaceDirNames(spaces)

	for spaceIndex, space := range spaces {
		fmt.Fprintf(&sb, "## %s\n\n", markdownText(space.Name))
		if space.Description != "" {
			fmt.Fprintf(&sb, "%s\n\n", space.Description)
		}
		if space.Instructions != "" {
			sb.WriteString("**AI Instructions:**\n\n")
			sb.WriteString(blockquote(space.Instructions))
			sb.WriteString("\n")
		}
		fmt.Fprintf(&sb, "- **UUID:** %s\n", space.UUID)
		if len(space.ThreadUUIDs) > 0 {
			fmt.Fprintf(&sb, "- **Threads:** %d\n", len(space.ThreadUUIDs))
		}
		if saved := savedFileCount(space.Files); saved > 0 {
			fmt.Fprintf(&sb, "- **Files:** %s (%d)\n", markdownLink("files", localLink(spaceDirs[spaceIndex], "files")+"/"), saved)
		}

		if len(space.SuggestedQueries) > 0 {
			sb.WriteString("\n**Suggested Queries:**\n\n")
			for _, q := range space.SuggestedQueries {
				fmt.Fprintf(&sb, "- %s\n", q)
			}
		}

		if len(space.Primers) > 0 {
			sb.WriteString("\n**Primers:**\n\n")
			for _, p := range space.Primers {
				fmt.Fprintf(&sb, "- *%s*\n", p.PrimerType)
				for _, q := range p.Queries {
					fmt.Fprintf(&sb, "  - %s\n", q)
				}
			}
		}

		if len(space.Skills) > 0 {
			sb.WriteString("\n**Skills:**\n\n")
			filenames := skillFilenames(space.Skills)
			for i, sk := range space.Skills {
				if sk.Body != "" {
					// Link relative to spaces.md, which lives in the spaces dir.
					// path.Join (forward slashes) keeps the Markdown link valid
					// on every OS, unlike filepath.Join on Windows.
					link := path.Join(spaceDirs[spaceIndex], "skills", filenames[i])
					sb.WriteString("- " + markdownLink(sk.Name, link))
				} else {
					fmt.Fprintf(&sb, "- %s", markdownText(sk.Name))
				}
				if sk.Description != "" {
					fmt.Fprintf(&sb, " — %s", sk.Description)
				}
				sb.WriteString("\n")
			}
		}

		sb.WriteString("\n---\n\n")
	}

	spacesMD := filepath.Join(dir, "spaces.md")
	if err := writeBytes(spacesMD, []byte(sb.String())); err != nil {
		return fmt.Errorf("could not write spaces markdown: %w", err)
	}

	// Copy thread markdown into each space folder.
	threadByUUID := make(map[string]*models.Thread, len(threads))
	for i := range threads {
		threadByUUID[threads[i].UUID] = &threads[i]
	}
	for i, space := range spaces {
		spaceDir := filepath.Join(dir, spaceDirs[i])

		// Write skill bodies as SKILL.md sidecar files.
		if err := writeSpaceSkillBodies(spaceDir, space.Skills); err != nil {
			return err
		}

		for _, uuid := range space.ThreadUUIDs {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			thread := threadByUUID[uuid]
			if thread == nil {
				continue
			}
			threadDir := filepath.Join(spaceDir, "threads", threadDirName(thread.Slug, thread.UUID))
			if err := writeThreadMarkdown(threadDir, "../../../..", thread); err != nil {
				return err
			}
		}
	}

	return nil
}

// writeSpaceSkillBodies writes each skill's SKILL.md body into a skills/
// subfolder of baseDir (a space or the account directory). Skills without a
// fetched body are skipped. Filenames are collision-free across the slice and
// agree with the links written by the caller.
func writeSpaceSkillBodies(baseDir string, skills []models.Skill) error {
	_, err := writeSkillBodies(baseDir, skills)
	return err
}

// ExportUser writes the user profile as Markdown.
func (e *MarkdownExporter) ExportUser(user *models.User) error {
	dir := filepath.Join(e.OutputDir, "profile")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create profile directory: %w", err)
	}

	var sb strings.Builder
	sb.WriteString("# Perplexity Profile\n\n")
	fmt.Fprintf(&sb, "- **Name:** %s\n", markdownText(user.Name))
	fmt.Fprintf(&sb, "- **Email:** %s\n", user.Email)
	if user.Subscription != "" {
		fmt.Fprintf(&sb, "- **Subscription:** %s\n", user.Subscription)
	}
	fmt.Fprintf(&sb, "- **User ID:** %s\n", user.ID)

	path := filepath.Join(dir, "user.md")
	if err := writeBytes(path, []byte(sb.String())); err != nil {
		return fmt.Errorf("could not write profile markdown: %w", err)
	}

	return nil
}

// ExportAccount writes account-wide data (currently global skills) as Markdown.
//
// Global skills apply to every request regardless of space, so they are written
// once under account/ rather than per space. Bodies go to account/skills/ and
// account/global-skills.md links to them.
func (e *MarkdownExporter) ExportAccount(account *models.Account) error {
	if account == nil {
		return nil
	}
	dir := filepath.Join(e.OutputDir, "account")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("could not create account directory: %w", err)
	}

	// Write skill bodies first so the links below point at real files.
	if err := writeSpaceSkillBodies(dir, account.GlobalSkills); err != nil {
		return err
	}

	var sb strings.Builder
	sb.WriteString("# Global Skills\n\n")
	sb.WriteString("Account-wide skills applied to every request, regardless of space.\n\n")

	if len(account.GlobalSkills) == 0 {
		sb.WriteString("_No global skills._\n")
	} else {
		filenames := skillFilenames(account.GlobalSkills)
		for i, sk := range account.GlobalSkills {
			if sk.Body != "" {
				// Link relative to global-skills.md, which lives in the account
				// dir. path.Join keeps forward slashes for portable Markdown.
				link := path.Join("skills", filenames[i])
				sb.WriteString("- " + markdownLink(sk.Name, link))
			} else {
				fmt.Fprintf(&sb, "- %s", markdownText(sk.Name))
			}
			if sk.Description != "" {
				fmt.Fprintf(&sb, " — %s", sk.Description)
			}
			sb.WriteString("\n")
		}
	}

	out := filepath.Join(dir, "global-skills.md")
	if err := writeBytes(out, []byte(sb.String())); err != nil {
		return fmt.Errorf("could not write global skills markdown: %w", err)
	}
	return nil
}

// writeArtifactList appends the thread's artifacts: saved files are linked
// relative to the thread's folder, link-only artifacts link to their target,
// and the rest are listed by name.
func writeArtifactList(sb *strings.Builder, toRoot string, artifacts []models.Artifact) {
	if len(artifacts) == 0 {
		return
	}
	sb.WriteString("## Artifacts\n\n")
	for _, a := range artifacts {
		name := cmp.Or(a.Filename, a.Caption, a.ID)
		switch {
		case a.File != "":
			sb.WriteString("- " + markdownLink(name, toRoot+"/"+localLink(a.File)))
		case a.URL != "":
			sb.WriteString("- " + markdownLink(name, a.URL))
		default:
			sb.WriteString("- " + markdownText(name) + " (not downloaded)")
		}
		kind := strings.ReplaceAll(strings.ToLower(a.Type), "_", " ")
		if kind != "" {
			sb.WriteString(" — " + markdownText(kind))
		}
		if a.Caption != "" && a.Caption != name {
			sb.WriteString(": " + markdownText(a.Caption))
		}
		sb.WriteString("\n")
	}
}

// savedFileCount counts the project files that were saved to disk.
func savedFileCount(files []models.ProjectFile) int {
	n := 0
	for _, f := range files {
		if f.File != "" {
			n++
		}
	}
	return n
}

// localLink joins forward-slash path parts into a relative link target,
// percent-encoding each component so names with spaces, '#', '?' or '%'
// still point at the file.
func localLink(parts ...string) string {
	segments := strings.Split(path.Join(parts...), "/")
	for i, s := range segments {
		if s != ".." && s != "." {
			segments[i] = url.PathEscape(s)
		}
	}
	return strings.Join(segments, "/")
}

// threadDir returns the output directory for a thread.
func (e *MarkdownExporter) threadDir(thread *models.Thread) string {
	return filepath.Join(e.OutputDir, "threads", threadDirName(thread.Slug, thread.UUID))
}

// blockquote renders text as a Markdown blockquote, prefixing every line with
// "> " so multi-line instructions render correctly instead of collapsing into
// a single quoted line. The result ends with a trailing newline.
func blockquote(text string) string {
	var sb strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			sb.WriteString(">\n")
			continue
		}
		sb.WriteString("> ")
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	return sb.String()
}

// markdownText escapes plain text, such as a title or a name, for inline
// Markdown: it cannot start a link, code span, emphasis, HTML tag or entity,
// and stays on one line. Answers, queries and descriptions are Markdown as
// written and are not passed through it.
func markdownText(s string) string {
	return markdownTextEscaper.Replace(s)
}

// markdownLink renders a Markdown link whose text and target cannot break out
// of the link syntax. The target is checked before it is written, and written
// so that Markdown reads back exactly the checked URL: backslashes, spaces and
// angle brackets are percent-encoded and & is written as &amp;, so neither a
// backslash escape nor an entity such as &#58; can change it. Targets with
// parentheses are wrapped in <...>. Targets that do
// not parse, or whose scheme is not http(s) or mailto (javascript:, data:,
// ...), are shown as plain text instead.
func markdownLink(text, target string) string {
	text = markdownText(text)
	u, err := url.Parse(target)
	if err != nil || target == "" || !allowedLinkScheme(u.Scheme) {
		return text
	}
	target = markdownLinkTarget.Replace(target)
	if strings.ContainsAny(target, "()") {
		target = "<" + target + ">"
	}
	return "[" + text + "](" + target + ")"
}

var (
	markdownTextEscaper = strings.NewReplacer(
		`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`,
		"<", `\<`, ">", `\>`, "&", `\&`, "!", `\!`, "|", `\|`, "~", `\~`,
		"\r\n", " ", "\r", " ", "\n", " ",
	)
	markdownLinkTarget = strings.NewReplacer(`\`, "%5C", "<", "%3C", ">", "%3E", " ", "%20", "&", "&amp;")
)

// allowedLinkScheme reports whether a link target with this scheme may be
// written as a link: relative targets, http(s) and mailto, in any case.
func allowedLinkScheme(scheme string) bool {
	return scheme == "" || strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "mailto")
}
