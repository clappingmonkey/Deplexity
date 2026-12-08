package models

import (
	"encoding/json"
	"time"
)

// User represents a Perplexity user profile.
type User struct {
	ID           string `json:"id"`
	Email        string `json:"email"`
	Name         string `json:"name"`
	Subscription string `json:"subscription,omitempty"`
}

// Thread represents a conversation thread.
type Thread struct {
	UUID      string    `json:"uuid"`
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	SpaceUUID string    `json:"space_uuid,omitempty"`
	// ContextUUID is the thread's context UUID from the listing, which
	// generated artifacts refer to (it differs from UUID).
	ContextUUID string  `json:"context_uuid,omitempty"`
	Entries     []Entry `json:"entries,omitempty"`
	// Artifacts are the thread's generated files, attached for rendering
	// only. artifacts/index.json is their exported record.
	Artifacts    []Artifact `json:"-"`
	Bookmarked   bool       `json:"bookmarked,omitempty"`
	Complete     bool       `json:"complete"`
	CacheVersion int        `json:"cache_version,omitempty"`
	// NextCursor is the pagination cursor to resume from when Complete is
	// false. The entries already fetched are persisted alongside it.
	NextCursor string `json:"next_cursor,omitempty"`
	// ListedUpdatedAt is the listing timestamp the fetch that wrote this
	// file started from. A checkpoint is only resumed for the same listing.
	ListedUpdatedAt time.Time `json:"listed_updated_at,omitzero"`
}

// Entry represents a single query-response pair within a thread.
type Entry struct {
	UUID string `json:"uuid"`
	// Key identifies an entry the API gave no UUID, so page-boundary
	// duplicates can be dropped (also after resuming from a checkpoint).
	Key         string    `json:"key,omitempty"`
	Query       string    `json:"query"`
	Answer      string    `json:"answer"`
	Sources     []Source  `json:"sources,omitempty"`
	Model       string    `json:"model,omitempty"`
	SearchFocus string    `json:"search_focus,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// Source represents a citation/reference from an answer.
type Source struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
	Favicon string `json:"favicon,omitempty"`
}

// Space represents a Perplexity Space (collection).
//
// Core identity fields (Name, UpdatedAt) keep their existing JSON keys for
// backwards compatibility. Fields added for issue #61 use the raw API names.
type Space struct {
	UUID         string    `json:"uuid"`
	Name         string    `json:"name"`
	Slug         string    `json:"slug,omitempty"`
	Emoji        string    `json:"emoji,omitempty"`
	Description  string    `json:"description,omitempty"`
	Instructions string    `json:"instructions,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
	ThreadUUIDs  []string  `json:"thread_uuids,omitempty"`

	// Enrichment fields from GET /rest/collections/get_collection (issue #61).
	URL                             string          `json:"url,omitempty"`
	KnowledgeDreamInstructions      string          `json:"knowledge_dream_instructions,omitempty"`
	ProjectStatusSummaryInstruction string          `json:"project_status_summary_instruction,omitempty"`
	SuggestedQueries                []string        `json:"suggested_queries,omitempty"`
	Primers                         []Primer        `json:"primers,omitempty"`
	FocusedWebConfig                json.RawMessage `json:"focused_web_config,omitempty"`
	MemoryMode                      string          `json:"memory_mode,omitempty"`
	Access                          int             `json:"access,omitempty"`
	UserPermission                  int             `json:"user_permission,omitempty"`
	ThreadCount                     int             `json:"thread_count,omitempty"`
	PageCount                       int             `json:"page_count,omitempty"`
	FileCount                       int             `json:"file_count,omitempty"`

	// Skills attached to this space (scope == "collection").
	Skills []Skill `json:"skills,omitempty"`

	// Files are the space's uploaded project files.
	Files []ProjectFile `json:"files,omitempty"`
}

// ProjectFile is a file uploaded to a space.
type ProjectFile struct {
	// Path is the file's path in the space as the API reports it.
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type,omitempty"`
	// File is where the file was saved, relative to the export folder, with
	// forward slashes. Empty when it was not downloaded.
	File string `json:"file,omitempty"`
}

// Artifact is a file or link Perplexity generated in a thread (images,
// documents, apps, charts and so on).
type Artifact struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Filename  string    `json:"filename,omitempty"`
	Caption   string    `json:"caption,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	// ContextUUID matches Thread.ContextUUID of the thread it came from.
	ContextUUID string `json:"context_uuid,omitempty"`
	EntryUUID   string `json:"entry_uuid,omitempty"`
	SpaceUUID   string `json:"space_uuid,omitempty"`
	// ThreadUUID is the exported thread it belongs to, when that is known.
	ThreadUUID string `json:"thread_uuid,omitempty"`
	ThreadPath string `json:"thread_path,omitempty"`
	// URL is the target of a link-only artifact (external link, pull
	// request), which has no file to download.
	URL string `json:"url,omitempty"`
	// File is where the artifact was saved, relative to the export folder,
	// with forward slashes. Empty when it was not downloaded.
	File string `json:"file,omitempty"`
	Size int64  `json:"size,omitempty"`
	// Location is the API's signed storage location. It expires and carries
	// credentials, so it is never written out.
	Location string `json:"-"`
}

// SkippedFile is a project file or artifact that was deliberately not
// downloaded, for example because it is larger than --max-file-size.
type SkippedFile struct {
	Section string `json:"section"`
	Item    string `json:"item"`
	Size    int64  `json:"size,omitempty"`
	Reason  string `json:"reason"`
}

// Primer is a primer entry on a space (grouped queries by type).
type Primer struct {
	PrimerType string   `json:"primer_type"`
	Queries    []string `json:"queries"`
}

// Skill represents a skill attached to a space. The SKILL.md body is fetched
// during enrichment (the source URL is a short-lived pre-signed link) and
// written to a sidecar file by the exporters; it is not embedded in JSON.
type Skill struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Scope       string            `json:"scope,omitempty"`
	Categories  []string          `json:"categories,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	CreatedAt   string            `json:"created_at,omitempty"`
	UpdatedAt   string            `json:"updated_at,omitempty"`
	// BodyFile is the relative path to the written SKILL.md (e.g. "skills/git-commit.md").
	BodyFile string `json:"body_file,omitempty"`
	// Body holds the fetched SKILL.md content. Not serialized to JSON; written
	// to a sidecar file by the exporters.
	Body string `json:"-"`
}

// Account holds account-wide data that applies across all spaces and requests,
// as opposed to Space-scoped configuration. It is a container so future
// account-wide resources (settings, connectors, rate limits) can be added
// without reshaping the export surface.
type Account struct {
	// GlobalSkills are account-wide skills (scope == "global") applied to every
	// request regardless of space, unlike Space.Skills which are collection
	// scoped. Bodies are fetched during listing and written to sidecar files by
	// the exporters; they are not embedded in JSON.
	GlobalSkills []Skill `json:"global_skills,omitempty"`
}

// ExportManifest holds metadata about an export run.
type ExportManifest struct {
	Version         string                `json:"version"`
	ExportedAt      time.Time             `json:"exported_at"`
	Formats         []string              `json:"formats"`
	Counts          ExportCounts          `json:"counts"`
	ThreadsComplete bool                  `json:"threads_complete"`
	ExpectedThreads int                   `json:"expected_threads"`
	FailedThreads   []ThreadExportFailure `json:"failed_threads,omitempty"`
	// SectionsComplete is false when spaces, space details, skills or global
	// skills could only be exported in part; FailedSections lists what failed.
	SectionsComplete bool             `json:"sections_complete"`
	FailedSections   []SectionFailure `json:"failed_sections,omitempty"`
	// SkippedFiles were left out on purpose (size limit); they do not make
	// the export incomplete.
	SkippedFiles []SkippedFile     `json:"skipped_files,omitempty"`
	ThreadIndex  map[string]string `json:"thread_index,omitempty"` // uuid -> slug
}

// SectionFailure identifies a non-thread part of the export that failed. The
// rest of the export is still written.
type SectionFailure struct {
	Section string `json:"section"`
	Item    string `json:"item,omitempty"`
	Error   string `json:"error"`
}

const (
	SectionSpaces       = "spaces"
	SectionSpaceDetail  = "space_detail"
	SectionSpaceSkills  = "space_skills"
	SectionSkillDetail  = "skill_detail"
	SectionSkillBody    = "skill_body"
	SectionGlobalSkills = "global_skills"
	// SectionFormat is an output format (json, markdown, pdf) that failed.
	SectionFormat = "format"
	// SectionProjectFiles is a space's file list or one of its files.
	SectionProjectFiles = "project_files"
	// SectionArtifacts is the artifact list or one artifact.
	SectionArtifacts = "artifacts"
)

// ThreadExportFailure identifies a thread that could not be exported during a run.
type ThreadExportFailure struct {
	UUID  string `json:"uuid"`
	Title string `json:"title,omitempty"`
	Stage string `json:"stage"`
	Error string `json:"error"`
}

const (
	ThreadExportStageFetch = "fetch"
	ThreadExportStageWrite = "write"
	ThreadExportStageLoad  = "load"
)

// ExportCounts holds the number of each item type exported.
type ExportCounts struct {
	Threads      int `json:"threads"`
	Spaces       int `json:"spaces"`
	Bookmarks    int `json:"bookmarks"`
	Sources      int `json:"sources"`
	GlobalSkills int `json:"global_skills"`
	ProjectFiles int `json:"project_files"`
	Artifacts    int `json:"artifacts"`
}

// ThreadIndex holds the cached list of thread UUIDs for resumable export.
type ThreadIndex struct {
	// Version is ThreadIndexVersion for indexes that record per-thread
	// fetch watermarks; older indexes have none.
	Version   int         `json:"version,omitempty"`
	Threads   []ThreadRef `json:"threads"`
	Total     int         `json:"total"`
	FetchedAt time.Time   `json:"fetched_at"`
	Complete  bool        `json:"complete"` // false if listing was interrupted
}

// ThreadIndexVersion is the version of thread_index.json this build writes.
// Version 1 added fetched_updated_at and cache_slug.
const ThreadIndexVersion = 1

// ThreadRef is a lightweight reference to a thread from the list endpoint.
type ThreadRef struct {
	UUID          string    `json:"uuid"`
	Slug          string    `json:"slug,omitempty"`
	Title         string    `json:"title"`
	SpaceUUID     string    `json:"space_uuid,omitempty"`
	ContextUUID   string    `json:"context_uuid,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
	RetryRequired bool      `json:"retry_required,omitempty"`
	// FetchedUpdatedAt is the list UpdatedAt the cached detail was fetched
	// at. --refresh re-fetches a thread whose UpdatedAt is newer. It is kept
	// separately from UpdatedAt because a listing can be saved without the
	// detail being fetched again (an interrupted or non-refresh run).
	FetchedUpdatedAt time.Time `json:"fetched_updated_at,omitzero"`
	// SpaceKnown marks SpaceUUID as coming from a listing that reports space
	// membership, so an empty SpaceUUID means "in no space". Refs from older
	// indexes do not have it, and their empty SpaceUUID means "unknown".
	SpaceKnown bool `json:"space_known,omitempty"`
	// CacheSlug is the slug the cached detail was written under. It is kept
	// across interrupted runs so a checkpoint is still found after a rename.
	CacheSlug         string    `json:"cache_slug,omitempty"`
	PreviousUpdatedAt time.Time `json:"-"`
	PreviousSlug      string    `json:"-"`
}

// SavedSession represents the persisted authentication session.
type SavedSession struct {
	SessionToken string    `json:"session_token"`
	CSRFToken    string    `json:"csrf_token,omitempty"`
	Cookies      []Cookie  `json:"cookies"`
	SavedAt      time.Time `json:"saved_at"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
}

// Cookie represents a simplified browser cookie for persistence.
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires,omitempty"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"http_only"`
}
