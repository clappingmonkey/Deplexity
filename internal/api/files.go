package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/clappingmonkey/deplexity/internal/models"
)

const (
	// maxProjectFileTreePages bounds the folder walk of one space. A space
	// holds at most 10,000 files; every folder takes at least one page, so
	// this leaves room for one folder per file plus paging.
	maxProjectFileTreePages = 50000

	// maxAssetPages bounds the artifact listing (40 per page).
	maxAssetPages  = 5000
	assetPageLimit = 40

	// assetTypes is every artifact type the web app's library asks for.
	assetTypes = "PDF_FILE,DOCX_FILE,XLSX_FILE,RESEARCH_REPORT,DOC_FILE,GENERATED_IMAGE,GENERATED_VIDEO,APP,VISUALIZATION,SLIDES,AUDIO_FILE,MODEL_3D,CHART,CODE_FILE,EXTERNAL_URL,PULL_REQUEST"
)

// linkOnlyAssetTypes are artifacts whose location is the link itself, with
// no file to download.
var linkOnlyAssetTypes = map[string]bool{
	"EXTERNAL_URL": true,
	"PULL_REQUEST": true,
}

// LinkOnlyArtifact reports whether an artifact type is a link with no file to
// download.
func LinkOnlyArtifact(assetType string) bool {
	return linkOnlyAssetTypes[assetType]
}

// ListProjectFiles lists every file uploaded to a space, walking its folders.
// Each folder is paged by cursor; a repeated cursor, a folder seen twice or
// more than maxProjectFileTreePages pages is an error rather than a loop.
func ListProjectFiles(ctx context.Context, c getter, spaceUUID string) ([]models.ProjectFile, error) {
	if spaceUUID == "" {
		return nil, errors.New("space has no UUID")
	}
	var files []models.ProjectFile
	seenFiles := make(map[string]bool)
	seenDirs := map[string]bool{"": true}
	queue := []string{""}
	pages := 0

	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		cursor := ""
		seenCursors := make(map[string]bool)
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			pages++
			if pages > maxProjectFileTreePages {
				return nil, fmt.Errorf("project file listing exceeded %d pages", maxProjectFileTreePages)
			}
			var page ProjectFilesTreeResponse
			if err := c.Get(ctx, projectFilesTreePath(spaceUUID, dir, cursor), &page); err != nil {
				return nil, fmt.Errorf("failed to list project files: %w", err)
			}
			for _, e := range page.Entries {
				p := e.Path
				if p == "" && e.Name != "" {
					p = path.Join(dir, e.Name)
				}
				if p == "" {
					continue
				}
				switch strings.ToLower(e.Kind) {
				case "file":
					if seenFiles[p] {
						continue
					}
					seenFiles[p] = true
					files = append(files, models.ProjectFile{Path: p, Size: e.Size, ContentType: e.ContentType})
				case "dir", "directory", "folder":
					if !seenDirs[p] {
						seenDirs[p] = true
						queue = append(queue, p)
					}
				default:
					// Fail rather than report a space with files missing.
					return nil, fmt.Errorf("project file listing has an entry of unknown kind %q", e.Kind)
				}
			}
			if page.NextCursor == nil || *page.NextCursor == "" {
				break
			}
			cursor = *page.NextCursor
			if seenCursors[cursor] {
				return nil, errors.New("project file listing repeated a page cursor")
			}
			seenCursors[cursor] = true
		}
	}
	return files, nil
}

// projectFilesTreePath builds the listing URL of one folder page. The cursor
// parameter name follows the other cursor-paged endpoints; no recorded space
// had a second page.
func projectFilesTreePath(spaceUUID, dir, cursor string) string {
	p := fmt.Sprintf("/rest/collections/%s/project_files/tree?path=%s&version=%s&source=default",
		url.PathEscape(spaceUUID), url.QueryEscape(dir), apiVersion)
	if cursor != "" {
		p += "&cursor=" + url.QueryEscape(cursor)
	}
	return p
}

// ProjectFileURL returns a short-lived signed download URL for a project file.
func ProjectFileURL(ctx context.Context, c poster, spaceUUID, filePath string) (string, error) {
	var resp ProjectFileDownloadResponse
	p := fmt.Sprintf("/rest/collections/%s/project_files/download_url?version=%s&source=default", url.PathEscape(spaceUUID), apiVersion)
	if err := c.Post(ctx, p, map[string]string{"path": filePath}, &resp); err != nil {
		return "", fmt.Errorf("failed to get download link: %w", err)
	}
	if resp.SignedURL == "" {
		return "", errors.New("no download link in response")
	}
	return resp.SignedURL, nil
}

// ListArtifacts lists every generated artifact (images, documents, apps,
// charts, links and so on) across all threads. Deleted artifacts are left
// out. A repeated cursor or more than maxAssetPages pages is an error.
func ListArtifacts(ctx context.Context, c poster) ([]models.Artifact, error) {
	var artifacts []models.Artifact
	seen := make(map[string]bool)
	seenCursors := make(map[string]bool)
	var cursor *string
	endpoint := fmt.Sprintf("/rest/assets/search?version=%s&source=default", apiVersion)

	for page := 0; ; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if page >= maxAssetPages {
			return nil, fmt.Errorf("artifact listing exceeded %d pages", maxAssetPages)
		}
		var resp AssetSearchResponse
		req := AssetSearchRequest{AssetType: assetTypes, Limit: assetPageLimit, Cursor: cursor}
		if err := c.Post(ctx, endpoint, req, &resp); err != nil {
			return nil, fmt.Errorf("failed to list artifacts: %w", err)
		}
		for _, e := range resp.Entries {
			a := e.Asset
			if a.AssetID == "" || seen[a.AssetID] {
				continue
			}
			if a.DeleteState != "" && a.DeleteState != "ACTIVE" {
				continue
			}
			seen[a.AssetID] = true
			artifacts = append(artifacts, toArtifact(a))
		}
		if resp.NextCursor == nil || *resp.NextCursor == "" {
			return artifacts, nil
		}
		if seenCursors[*resp.NextCursor] {
			return nil, errors.New("artifact listing repeated a page cursor")
		}
		seenCursors[*resp.NextCursor] = true
		cursor = resp.NextCursor
	}
}

func toArtifact(a Asset) models.Artifact {
	artifact := models.Artifact{
		ID:          a.AssetID,
		Type:        a.AssetType,
		Filename:    a.Filename,
		Caption:     a.Caption,
		ContextUUID: a.ContextUUID,
		EntryUUID:   a.EntryUUID,
		ThreadPath:  a.SourceThreadPath,
	}
	if a.CollectionUUID != nil {
		artifact.SpaceUUID = *a.CollectionUUID
	}
	if a.CreatedAt > 0 && a.CreatedAt < math.MaxInt64 {
		sec, frac := math.Modf(a.CreatedAt)
		artifact.CreatedAt = time.Unix(int64(sec), int64(frac*1e9)).UTC()
	}
	if linkOnlyAssetTypes[a.AssetType] {
		// The location of a link is the link; keep it only when it is one.
		if u, err := url.Parse(a.Location); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
			artifact.URL = a.Location
		}
	} else {
		artifact.Location = a.Location
	}
	return artifact
}

// ArtifactURL returns a short-lived signed download URL for an artifact.
func ArtifactURL(ctx context.Context, c poster, a models.Artifact) (string, error) {
	if a.Location == "" {
		return "", errors.New("artifact has no file")
	}
	var resp AssetDownloadResponse
	p := fmt.Sprintf("/rest/deeper-research/download-asset?version=%s&source=default", apiVersion)
	if err := c.Post(ctx, p, AssetDownloadRequest{URL: a.Location, Filename: a.Filename}, &resp); err != nil {
		return "", fmt.Errorf("failed to get download link: %w", err)
	}
	if resp.FileURL == "" {
		return "", errors.New("no download link in response")
	}
	return resp.FileURL, nil
}
