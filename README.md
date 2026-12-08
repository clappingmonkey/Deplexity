# Deplexity

**Export your Perplexity AI conversations, spaces, files, and profile — fully offline, no API key required.**

Deplexity is a CLI tool that authenticates via your browser session and exports all your Perplexity AI data into portable formats (JSON, Markdown, PDF). Built in pure Go with zero runtime dependencies.

<p align="center">
  <img src="demo.gif" alt="Deplexity demo — exporting Perplexity threads to JSON, Markdown, and PDF" width="800">
</p>

---

## Why Deplexity?

Perplexity AI has no official data export feature. Your research threads, curated spaces, and citation-rich answers are locked inside their platform. Deplexity gives you:

- **Full ownership** of your data in open formats
- **Offline archives** you can search, version-control, or feed into other tools
- **PDF reports** with source attribution — no browser or LaTeX needed
- **Incremental backups** — resumable exports pick up where they left off

---

## Installation

### From source (requires Go 1.27+)

```bash
go install github.com/clappingmonkey/deplexity/cmd/deplexity@latest
```

### From source with Bazel

```bash
bazel build //cmd/deplexity
# Binary at: bazel-bin/cmd/deplexity/deplexity_/deplexity
```

### Pre-built binaries

Download from [Releases](https://github.com/clappingmonkey/deplexity/releases).
Each release has a `checksums.txt`, a CycloneDX SBOM per binary (`<binary file name>.cdx.json`, e.g. `deplexity-windows-amd64.exe.cdx.json`, listing every Go module compiled in), and a signed build provenance attestation covering all of them. To check that a binary or its SBOM was built by this repository's release workflow:

```bash
gh attestation verify deplexity-darwin-arm64 --repo clappingmonkey/Deplexity
gh attestation verify deplexity-darwin-arm64.cdx.json --repo clappingmonkey/Deplexity
# The SBOM is also attested against the binary it describes:
gh attestation verify deplexity-darwin-arm64 --repo clappingmonkey/Deplexity \
  --predicate-type https://cyclonedx.org/bom
```

`checksums.txt` lists the binaries and the SBOMs. To scan Deplexity for known vulnerabilities, scan the source (`osv-scanner scan source -r .`); `osv-scanner scan --sbom` currently misreads the Go version recorded in these SBOMs and reports Go standard library issues that were fixed long ago.

---

## Quick Start

```bash
# 1. Authenticate (opens browser — log in to Perplexity)
deplexity login

# 2. Export everything
deplexity export

# 3. Check your data
ls deplexity-export/
```

That's it. Your threads, spaces, space files, generated artifacts, and profile are now in `./deplexity-export/`.

---

## Usage

### Authentication

```bash
# Interactive browser login (recommended)
deplexity login

# Use a specific Chromium-based browser (or set DEPLEXITY_BROWSER)
deplexity login --browser "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"

# Headless/server: provide the session cookie directly.
# Prefer stdin, so the token stays out of shell history and the process list:
deplexity login --cookie -                    # paste the token (hidden), or pipe it in
# DEPLEXITY_COOKIE is also read (e.g. from a CI secret). Typed inline it still
# lands in shell history, and same-user processes can read the environment.
DEPLEXITY_COOKIE="$SECRET_FROM_CI" deplexity login

# Check session status
deplexity status

# Remove saved session
deplexity logout
```

The session token is stored at `~/.config/deplexity/session.json` (mode 0600, directory 0700). It is written atomically, and Deplexity warns if the file or directory becomes readable by other users.

### Export

```bash
# Export with defaults (JSON + Markdown)
deplexity export

# Export to a specific directory
deplexity export -o ~/backups/perplexity

# Export as PDF
deplexity export -f pdf

# Export all formats
deplexity export -f json -f markdown -f pdf

# Show what an export would fetch, download and render, and write nothing
deplexity export -n                    # or --dry-run; works with every other flag

# Re-fetch thread index even if a cached one exists
deplexity export --refresh

# Verbose output (show API calls and timing)
deplexity export -v

# Export only threads (skip spaces/profile)
deplexity export --no-spaces --no-profile

# Skip downloaded files (space project files and generated artifacts)
deplexity export --no-files            # or --no-project-files / --no-artifacts

# Skip files larger than 200 MB (default: 1GiB; 0 = no limit)
deplexity export --max-file-size 200MB

# Adjust rate limiting (milliseconds between requests)
deplexity export --delay 1000

# Control PDF parallelism (default: auto-detect CPU count)
deplexity export -f pdf --pdf-workers 4

# Change the per-PDF render timeout (default: 30m; 0 disables)
deplexity export -f pdf --pdf-timeout 1h

# Re-render every PDF, even ones that are already up to date
deplexity export -f pdf --force-pdf
```

Run `deplexity export --help` for the full flag list.

`--dry-run` (`-n`) prints what the same command would do, with the sizes the
listings give: threads to fetch (new or changed) and threads already saved,
spaces, project files to download with their sizes, files over
`--max-file-size`, artifacts to download (their sizes are known only after
download), and PDFs to render (for a changed thread that is known only after
fetching it). Without `-v` each list shows the first 20 items.
Besides the usual session check it makes only listing requests (threads,
spaces, project files, artifacts), never fetches thread details, download
links or files, and writes nothing: not
even the output folder, the thread index or `manifest.json`. A listing that
fails makes it exit non-zero.

Each PDF is rendered in an isolated helper process. Ctrl+C terminates active PDF
renderers, and a renderer that exceeds `--pdf-timeout` is killed so one
pathological document cannot block an unattended export forever. A timeout names
the affected thread explicitly, leaves any existing PDF unchanged, cancels the
remaining PDF work, and exits non-zero.

#### Space files and artifacts

Besides threads, an export downloads the files uploaded to each space (project
files) and the artifacts Perplexity generated for you (images, charts, slides,
documents, apps and more). This can make an export much larger than before, so
Deplexity first prints how many files there are and how big the project files
are, then downloads them one at a time:

```
Listing project files... 3 files, 1.3 MiB
Listing artifacts... 2 artifacts (0 links only; sizes are known only after download)
```

- Project files are saved under `spaces/<space-name>-<space-id>/files/` with
  their original folder names, file names and letter case. Characters that are
  not allowed in file names on Windows or macOS are replaced with `_`, and names
  that differ only in letter case or Unicode spelling (such as `é` typed as one
  or two characters) get a short suffix. Before writing, Deplexity also asks
  the file system whether a name already points to a file saved under another
  name in this run, so two files never end up as one, whatever rules the disk
  uses for names.
- Artifacts are saved under `artifacts/<type>/<date>-<name>` and listed in
  `artifacts/index.json`. Link-only artifacts (external links, pull requests) are
  listed with their link and not downloaded. Each thread's Markdown ends with a
  list of its artifacts, linked to the saved files.
- A file larger than `--max-file-size` (default `1GiB`, `0` = no limit) is not
  downloaded and is listed under `skipped_files` in `manifest.json`; this alone
  does not make the export fail. A file whose size is not known in advance is
  stopped once it passes the limit, and no partial file is kept.
- A project file already exported from the same path with the same size
  (recorded in `spaces/<space-name>-<space-id>/files.json`), or an artifact
  already listed in `artifacts/index.json` with its file present, is not
  downloaded again.
- Perplexity gives no checksum or change time for these files, so a file that
  changed upstream without changing size still looks up to date. Use
  `--refresh-files` (or `DEPLEXITY_REFRESH_FILES=true`) to download every file
  again.
- A download that receives less than 64 KiB in a minute is abandoned and counts
  as failed.
- Files are only added or replaced, never deleted: a file removed from a space
  or an artifact deleted on Perplexity stays in the export folder, but leaves
  `files.json` and `artifacts/index.json`.
- A failed download is listed under `failed_sections` in `manifest.json`, and
  the export exits non-zero after writing everything else. A download whose size
  differs from the size the space lists counts as failed and is not saved. An
  artifact that fails is retried once with a fresh link at the end.
- Project files need `--spaces` (the default). Use `--no-files`,
  `--no-project-files` or `--no-artifacts` (or set `DEPLEXITY_FILES`,
  `DEPLEXITY_PROJECT_FILES` or `DEPLEXITY_ARTIFACTS` to `false`) to skip them.

Download links are requested from Perplexity just before each file is
downloaded, because they expire. The files themselves come from Perplexity's
storage (Amazon S3) without your session cookie.

#### Incremental PDF export

PDF export skips threads whose PDF is already up to date, so re-running an export
only renders new or changed threads:

```
  PDF: 3/3 rendered, 689 up to date (3 workers)
```

A thread's PDF is re-rendered when anything it displays changes (title, created
date, questions, answers, models, source titles or source domains), when a
Deplexity release bumps its internal PDF layout version, or when the bundled PDF
library is upgraded. Changes to data the PDF does not show, such as update
timestamps, source snippets, or the rest of a source URL, do not trigger a
re-render.

PDFs exported by a Deplexity version without this feature have no fingerprint, so
the first PDF export after upgrading re-renders every thread once.

Each rendered PDF has a small fingerprint file next to it,
`threads/<thread-slug>-<thread-id>/.thread.pdf.fingerprint`. The fingerprint is
removed before a PDF is re-rendered and written only after the new PDF has been
saved, so a failed, timed-out, or interrupted render is retried on the next run.
Deleting a fingerprint file (or the PDF) forces that thread to be re-rendered.

`--force-pdf` ignores fingerprints and re-renders every PDF. `--refresh` re-fetches
thread data but does not by itself force a re-render; threads whose displayed
content changed are re-rendered automatically. After all PDFs render successfully,
every space folder receives a fresh copy of the canonical `thread.pdf`, including
threads that were skipped, so space folders stay in sync without re-rendering.

Run only one export at a time against the same output directory. Concurrent
exports into one directory are not supported: they share `thread_index.json`,
`manifest.json`, and the PDF fingerprints, and can leave a PDF paired with
another run's fingerprint.

### Resumable Exports

Export runs in two phases:

1. **Phase 1 — Index**: Fetches the list of all threads and caches it in `thread_index.json`. If listing is interrupted, the next run re-lists from the beginning and uses the incomplete cache only to preserve per-thread retry metadata. The upstream list is newest-first and can reorder, so a saved numeric offset is not a safe resume point.
2. **Phase 2 — Details**: Fetches full content for each thread. Already-fetched threads are skipped automatically.

Use `--refresh` to force re-fetching the thread index (e.g., after new conversations).
PDFs are then re-rendered only for threads whose content changed (see
[Incremental PDF export](#incremental-pdf-export)).

If one or more thread details cannot be fetched or written after retries, Deplexity
keeps and renders every thread that completed successfully, writes the failure
details to `manifest.json`, and exits with a non-zero status. Re-run the same export
command to retry the missing threads from the saved checkpoints. A cancelled export
stops immediately instead of being reported as a partial success.

### Output Structure

```
deplexity-export/
├── manifest.json              # Export metadata, thread completeness, and failures
├── thread_index.json          # Cached thread list (for resumable exports)
├── profile/
│   └── user.json
├── artifacts/                 # Generated artifacts (images, charts, apps, ...)
│   ├── index.json             # Every artifact, its thread, and its saved file or link
│   └── <type>/
│       └── <date>-<name>
├── account/                   # Account-wide data (not tied to any space)
│   ├── account.json           # Global skills metadata (referenced bodies below)
│   ├── global-skills.md       # Global skills overview (Markdown)
│   └── skills/                # Global skills' SKILL.md bodies
│       └── <skill-name>.md
├── spaces/
│   ├── index.json
│   ├── spaces.md
│   └── <space-name>-<space-id>/
│       ├── space.json         # Incl. AI instructions, suggested queries, primers, skills metadata
│       ├── skills/            # Attached skills' SKILL.md bodies (referenced by space.json)
│       │   └── <skill-name>.md
│       ├── files/             # The space's project files, original names and folders
│       └── threads/           # Self-contained copies of this space's threads
│           └── <thread-slug>-<thread-id>/
│               ├── thread.json
│               ├── thread.md
│               ├── thread.pdf
│               └── sources.json
└── threads/                   # Canonical flat list of all threads
    └── <thread-slug>-<thread-id>/
        ├── thread.json
        ├── thread.md
        ├── thread.pdf
        ├── .thread.pdf.fingerprint  # Hidden; lets later runs skip unchanged PDFs
        └── sources.json
```

Each space folder is self-contained — you can ZIP and share a single space without needing the top-level `threads/` directory.

Thread slugs from Perplexity are preserved in JSON metadata and the manifest. On
disk, every thread directory also includes a stable UUID-derived suffix so equal or
normalized slugs cannot overwrite each other. Existing UUID-only thread directories
remain readable and are left untouched when the canonical path is written. An export
created before its cached thread index is refreshed can temporarily add an
identity-suffixed UUID path before the final slug-based path is known; these older
paths are also retained rather than deleting backup data automatically.

Space exports capture each space's full context: its custom AI instructions, description, suggested queries, primers, and any attached skills. Skill definitions are written as `SKILL.md` files under `spaces/<space-name>-<space-id>/skills/` and referenced from `space.json`. The stable ID suffix prevents different spaces whose names normalize to the same filesystem name from overwriting each other. Older name-only space directories are left untouched when exporting into an existing output directory.

Account-wide **global skills** apply to every request regardless of space, so they are exported once under `account/` rather than duplicated per space. They are captured when spaces are exported (skip them with `--no-spaces`) and are written to JSON and Markdown outputs (`account/account.json`, `account/global-skills.md`, and bodies under `account/skills/`); PDF-only exports do not include them.

For automation, `manifest.json` reports `threads_complete`, `expected_threads`,
and `failed_threads`. Each failure includes its thread UUID, optional title, stage
(`fetch`, `write`, or `load`), and error message. `counts.threads` remains the
number of threads present in the current export. Failed space, skill, project file
and artifact items are in `failed_sections` (with `sections_complete: false`),
files over `--max-file-size` in `skipped_files`, and `counts.project_files` /
`counts.artifacts` give the number of project files saved and artifacts listed.

---

## Export Formats

| Format   | Best For                                    |
| -------- | ------------------------------------------- |
| JSON     | Programmatic access, backups, data pipelines |
| Markdown | Reading, note-taking apps, version control   |
| PDF      | Sharing, printing, archival                  |

---

## How It Works

1. **Login** — Opens a window of your installed Chrome, Chromium, Edge or Brave with a throwaway profile (or uses a provided cookie). Captures the `__Secure-next-auth.session-token` cookie after you authenticate normally.
2. **Fetch** — Uses Perplexity's internal REST API with your session cookie. TLS fingerprinting matches a real Chrome browser via [utls](https://github.com/refraction-networking/utls). Adaptive rate limiting keeps requests under Perplexity's anti-abuse threshold (~2 req/s).
3. **Export** — Converts raw API responses into clean domain models, then renders them in your chosen format(s). Exports are resumable — interrupted runs pick up where they left off.

No credentials are stored — only the session cookie (which expires in ~7 days).

---

## Building

Requires [Bazel 9.1+](https://bazel.build/install):

```bash
# Build
bazel build //cmd/deplexity

# Build with version stamping
bazel build //cmd/deplexity --config=release

# Run tests
bazel test //...

# Regenerate BUILD files after code changes
bazel run //:gazelle
```

Or with plain Go:

```bash
go build -o deplexity ./cmd/deplexity
go test ./...
```

---

## Architecture

```
cmd/deplexity/       CLI entrypoint (Kong framework)
internal/
├── api/             Raw API types + data fetching
├── auth/            Browser login, cookie management, session validation
├── client/          HTTP client: utls transport, adaptive rate limiting, retry with backoff
├── export/          JSON, Markdown, and PDF renderers
└── models/          Clean domain models (decoupled from API shape)
```

Key design decisions:
- **Pure Go** — Single static binary, no CGO, no external tools
- **Context propagation** — All operations are cancellable (first Ctrl+C cancels gracefully, second force-quits)
- **Layered architecture** — API types are separate from domain models; exporters are independent
- **Cloudflare bypass** — Chrome TLS fingerprint via `refraction-networking/utls`
- **Adaptive rate limiting** — Delay doubles after 429s, halves after sustained success
- **Two-phase export** — Thread index cached separately; detail fetching skips completed threads
- **PDF via gpdf** — Declarative grid layout, no browser/wkhtmltopdf/LaTeX dependency

---

## Requirements

- **Go 1.27+** (build only)
- **Chrome, Chromium, Edge or Brave** (for `deplexity login` only — not downloaded automatically; point to one with `--browser` / `DEPLEXITY_BROWSER`, or use `login --cookie`)
- No runtime dependencies for `export` or `login --cookie`

---

## Security

- Session tokens are stored with `0600` permissions in `~/.config/deplexity/`
- Export files follow your umask, and a file that is replaced keeps its current permissions. A new output folder is created private (`0700`); an existing one is not changed, but Deplexity warns if other users can read it. On Windows these modes do not set ACLs, so rely on the folder location there
- No credentials are ever logged or transmitted to third parties
- Requests to Perplexity use the same TLS fingerprint and headers as a real Chrome session
- Skill bodies, project files and artifacts are downloaded from the pre-signed storage URLs (Amazon S3) that Perplexity returns; these fetches deliberately carry **no** session cookie or Perplexity headers, so your credentials are never sent off-platform
- File and folder names from Perplexity are cleaned before use, and every file is written through a handle rooted at the export folder, so a name such as `../x` cannot write outside it

---

## Contributing

Contributions are welcome! Please:

1. Fork the repository
2. Create a feature branch
3. Run `bazel test //...` (all tests must pass)
4. Run `bazel run //:gazelle` if you added/removed files
5. Submit a pull request

---

## License

[MIT](LICENSE)

---

## Disclaimer

Deplexity is an independent, community-built tool. It is not affiliated with, endorsed by, or sponsored by Perplexity AI. Use responsibly and in accordance with Perplexity's terms of service.
