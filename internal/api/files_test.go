package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/clappingmonkey/deplexity/internal/models"
)

// fileAPI is a fake of the project file and artifact endpoints. Tree pages
// are keyed by "<dir>|<cursor>"; asset pages by cursor ("" for the first).
type fileAPI struct {
	tree       map[string]string
	assets     map[string]string
	postErr    error
	gets       []string
	posts      []string
	postBodies []string
}

func (f *fileAPI) Get(_ context.Context, path string, dest any) error {
	f.gets = append(f.gets, path)
	u, err := url.Parse(path)
	if err != nil {
		return err
	}
	q := u.Query()
	body, ok := f.tree[q.Get("path")+"|"+q.Get("cursor")]
	if !ok {
		return errors.New("no tree page for " + path)
	}
	return json.Unmarshal([]byte(body), dest)
}

func (f *fileAPI) Post(_ context.Context, path string, body, dest any) error {
	f.posts = append(f.posts, path)
	raw, _ := json.Marshal(body)
	f.postBodies = append(f.postBodies, string(raw))
	if f.postErr != nil {
		return f.postErr
	}
	switch {
	case strings.Contains(path, "/project_files/download_url"):
		return json.Unmarshal([]byte(`{"signed_url":"https://files.example.test/f?X-Amz-Signature=s","expires_at":"2026-01-01T00:00:00"}`), dest)
	case strings.Contains(path, "/deeper-research/download-asset"):
		return json.Unmarshal([]byte(`{"file_url":"https://files.example.test/a?X-Amz-Signature=s"}`), dest)
	case strings.Contains(path, "/rest/assets/search"):
		var req AssetSearchRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
		cursor := ""
		if req.Cursor != nil {
			cursor = *req.Cursor
		}
		page, ok := f.assets[cursor]
		if !ok {
			return errors.New("no asset page for cursor " + cursor)
		}
		return json.Unmarshal([]byte(page), dest)
	}
	return errors.New("unexpected post " + path)
}

func TestListProjectFilesWalksFoldersAndPages(t *testing.T) {
	f := &fileAPI{tree: map[string]string{
		"|":     `{"entries":[{"kind":"file","name":"a.txt","path":"a.txt","size":3,"content_type":"text/plain"},{"kind":"dir","name":"docs","path":"docs"}],"next_cursor":"c1"}`,
		"|c1":   `{"entries":[{"kind":"file","name":"b.pdf","path":"b.pdf","size":5}],"next_cursor":null}`,
		"docs|": `{"entries":[{"kind":"file","name":"c.md","path":"docs/c.md","size":7},{"kind":"directory","name":"docs","path":"docs"}],"next_cursor":""}`,
	}}
	files, err := ListProjectFiles(context.Background(), f, "space-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []models.ProjectFile{
		{Path: "a.txt", Size: 3, ContentType: "text/plain"},
		{Path: "b.pdf", Size: 5},
		{Path: "docs/c.md", Size: 7},
	}
	if len(files) != len(want) {
		t.Fatalf("files = %+v, want %+v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Errorf("files[%d] = %+v, want %+v", i, files[i], want[i])
		}
	}
	if len(f.gets) != 3 {
		t.Errorf("requests = %v, want 3 (the repeated docs folder is not listed again)", f.gets)
	}
	if !strings.HasPrefix(f.gets[0], "/rest/collections/space-1/project_files/tree?path=&") {
		t.Errorf("first request = %q", f.gets[0])
	}
}

func TestListProjectFilesRejectsRepeatedCursor(t *testing.T) {
	f := &fileAPI{tree: map[string]string{
		"|":   `{"entries":[],"next_cursor":"c1"}`,
		"|c1": `{"entries":[],"next_cursor":"c1"}`,
	}}
	if _, err := ListProjectFiles(context.Background(), f, "space-1"); err == nil || !strings.Contains(err.Error(), "repeated") {
		t.Fatalf("err = %v, want repeated cursor error", err)
	}
}

func TestListProjectFilesRejectsUnknownKind(t *testing.T) {
	f := &fileAPI{tree: map[string]string{
		"|": `{"entries":[{"kind":"file","name":"a.txt","path":"a.txt","size":1},{"kind":"symlink","name":"b","path":"b"}],"next_cursor":null}`,
	}}
	if _, err := ListProjectFiles(context.Background(), f, "space-1"); err == nil || !strings.Contains(err.Error(), `"symlink"`) {
		t.Fatalf("err = %v, want unknown kind error", err)
	}
}

func TestListProjectFilesNeedsSpaceUUID(t *testing.T) {
	if _, err := ListProjectFiles(context.Background(), &fileAPI{}, ""); err == nil {
		t.Fatal("expected error for empty space UUID")
	}
}

func TestListProjectFilesStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ListProjectFiles(ctx, &fileAPI{}, "space-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestProjectFileURL(t *testing.T) {
	f := &fileAPI{}
	u, err := ProjectFileURL(context.Background(), f, "space/1", "docs/c.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://files.example.test/") {
		t.Errorf("url = %q", u)
	}
	if !strings.HasPrefix(f.posts[0], "/rest/collections/space%2F1/project_files/download_url?") {
		t.Errorf("path = %q, want an escaped space UUID", f.posts[0])
	}
	if f.postBodies[0] != `{"path":"docs/c.md"}` {
		t.Errorf("body = %s", f.postBodies[0])
	}
}

func TestListArtifactsPagesAndMaps(t *testing.T) {
	f := &fileAPI{assets: map[string]string{
		"": `{"entries":[
			{"asset":{"asset_id":"a1","asset_type":"GENERATED_IMAGE","filename":"img.png","caption":"A cat","context_uuid":"ctx-1","entry_uuid":"e1","collection_uuid":null,"created_at":1700000000.5,"delete_state":"ACTIVE","location":"https://store.example.test/img.png?sig=1","source_thread_path":"/search/x"}},
			{"asset":{"asset_id":"a2","asset_type":"EXTERNAL_URL","filename":"","location":"https://example.test/page","delete_state":"ACTIVE"}}
		],"next_cursor":"next"}`,
		"next": `{"entries":[
			{"asset":{"asset_id":"a1","asset_type":"GENERATED_IMAGE","location":"https://store.example.test/img.png"}},
			{"asset":{"asset_id":"a3","asset_type":"PULL_REQUEST","location":"javascript:alert(1)"}},
			{"asset":{"asset_id":"a4","asset_type":"CHART","delete_state":"DELETED","location":"https://store.example.test/c"}},
			{"asset":{"asset_id":"a5","asset_type":"SLIDES","collection_uuid":"space-1","location":"https://store.example.test/s"}}
		],"next_cursor":null}`,
	}}
	artifacts, err := ListArtifacts(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 4 {
		t.Fatalf("got %d artifacts, want 4 (duplicate and deleted dropped): %+v", len(artifacts), artifacts)
	}
	img := artifacts[0]
	if img.ID != "a1" || img.Type != "GENERATED_IMAGE" || img.ContextUUID != "ctx-1" || img.EntryUUID != "e1" || img.Caption != "A cat" {
		t.Errorf("image = %+v", img)
	}
	if want := time.Unix(1700000000, 5e8).UTC(); !img.CreatedAt.Equal(want) {
		t.Errorf("created = %v, want %v", img.CreatedAt, want)
	}
	if img.Location == "" || img.URL != "" {
		t.Errorf("image location/url = %q/%q, want a location to download", img.Location, img.URL)
	}
	if link := artifacts[1]; link.URL != "https://example.test/page" || link.Location != "" {
		t.Errorf("link = %+v, want URL only", link)
	}
	if pr := artifacts[2]; pr.URL != "" || pr.Location != "" {
		t.Errorf("unsafe link kept: %+v", pr)
	}
	if artifacts[3].SpaceUUID != "space-1" {
		t.Errorf("space = %q", artifacts[3].SpaceUUID)
	}
	var first AssetSearchRequest
	if err := json.Unmarshal([]byte(f.postBodies[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first.Cursor != nil || first.Limit != assetPageLimit || !strings.Contains(first.AssetType, "GENERATED_IMAGE") {
		t.Errorf("first request = %s", f.postBodies[0])
	}
	if !strings.Contains(f.postBodies[0], `"cursor":null`) {
		t.Errorf("first request must send cursor null: %s", f.postBodies[0])
	}
}

func TestListArtifactsRejectsRepeatedCursor(t *testing.T) {
	f := &fileAPI{assets: map[string]string{
		"":  `{"entries":[],"next_cursor":"c"}`,
		"c": `{"entries":[],"next_cursor":"c"}`,
	}}
	if _, err := ListArtifacts(context.Background(), f); err == nil || !strings.Contains(err.Error(), "repeated") {
		t.Fatalf("err = %v, want repeated cursor error", err)
	}
}

func TestListArtifactsKeepsFatalErrors(t *testing.T) {
	f := &fileAPI{postErr: context.Canceled}
	if _, err := ListArtifacts(context.Background(), f); !IsFatal(err) {
		t.Fatalf("err = %v, want a fatal error", err)
	}
}

func TestArtifactURL(t *testing.T) {
	f := &fileAPI{}
	if _, err := ArtifactURL(context.Background(), f, models.Artifact{ID: "a"}); err == nil {
		t.Fatal("expected error for an artifact without a file")
	}
	u, err := ArtifactURL(context.Background(), f, models.Artifact{ID: "a", Location: "https://store.example.test/x", Filename: "x.png"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://files.example.test/") {
		t.Errorf("url = %q", u)
	}
	if f.postBodies[0] != `{"url":"https://store.example.test/x","filename":"x.png"}` {
		t.Errorf("body = %s", f.postBodies[0])
	}
}
