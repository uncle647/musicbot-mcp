package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func callBatch(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) BatchJobView {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	if result.IsError {
		t.Fatalf("%s returned an error: %v", name, result.Content)
	}
	text := firstText(t, result)
	var view BatchJobView
	if err := json.Unmarshal([]byte(text), &view); err != nil {
		t.Fatalf("decode %s result: %v (%s)", name, err, text)
	}
	return view
}

func callBatchError(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err == nil && (result == nil || !result.IsError) {
		t.Fatalf("%s unexpectedly succeeded", name)
	}
}

func TestBatchLyricsWritesOneFilePerTrack(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello\n[00:02.00]world"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	view := callBatch(t, session, "batch_lyrics", map[string]any{
		"inputs":       []string{"1", "2"},
		"platform":     "stub",
		"format":       "lrc",
		"output_dir":   out,
		"wait_seconds": 10,
	})

	if view.Status != batchStateDone {
		t.Fatalf("status = %q, want done (view %+v)", view.Status, view)
	}
	if view.Total != 2 || view.Finished != 2 || view.Succeeded != 2 || view.Failed != 0 {
		t.Fatalf("unexpected counters: %+v", view)
	}
	if view.Manifest == "" {
		t.Fatal("manifest path is empty")
	}
	for _, name := range []string{"Artist - First.lrc", "Artist - Second.lrc"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatalf("expected %s next to the other items: %v", name, err)
		}
	}

	data, err := os.ReadFile(view.Manifest)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if lines := strings.Count(strings.TrimSpace(string(data)), "\n") + 1; lines != 2 {
		t.Fatalf("manifest has %d lines, want 2:\n%s", lines, data)
	}
	if !strings.Contains(string(data), `"status":"ok"`) {
		t.Fatalf("manifest does not record the item outcome:\n%s", data)
	}
}

func TestBatchLyricsSkipsExistingTargetWithoutFetching(t *testing.T) {
	// lyrics stay nil on purpose: if the job fetched them, the item would fail.
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "First")}}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	target := filepath.Join(out, "Artist - First.lrc")
	if err := os.WriteFile(target, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("seed target: %v", err)
	}

	view := callBatch(t, session, "batch_lyrics", map[string]any{
		"inputs":       []string{"1"},
		"platform":     "stub",
		"format":       "lrc",
		"output_dir":   out,
		"wait_seconds": 10,
	})
	if view.Status != batchStateDone || view.Skipped != 1 || view.Failed != 0 {
		t.Fatalf("unexpected result: %+v", view)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "keep me" {
		t.Fatalf("existing lyric was modified: %q err=%v", data, err)
	}
}

func TestBatchLyricsReportsPartialFailure(t *testing.T) {
	stub := &stubPlatform{
		name:      "stub",
		tracks:    []platform.Track{sampleTrack("1", "First")},
		lyrics:    &platform.Lyrics{Plain: "[00:01.00]hello"},
		searchErr: errors.New("no catalogue results"),
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	view := callBatch(t, session, "batch_lyrics", map[string]any{
		"inputs":       []string{"1", "does-not-exist"},
		"platform":     "stub",
		"format":       "lrc",
		"output_dir":   out,
		"wait_seconds": 10,
	})
	if view.Status != batchStateDone {
		t.Fatalf("status = %q, want done", view.Status)
	}
	if view.Succeeded != 1 || view.Failed != 1 {
		t.Fatalf("counters = %+v, want one success and one failure", view)
	}
	if len(view.Errors) != 1 || view.Errors[0].Error == "" {
		t.Fatalf("failure not reported: %+v", view.Errors)
	}
	if lines := batchManifestLines(t, view.Manifest); lines != 2 {
		t.Fatalf("manifest lines = %d, want 2", lines)
	}
}

func TestBatchLyricsRejectsInvalidRequests(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "First")}}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	cases := map[string]map[string]any{
		"nothing to do":      {},
		"inputs and source":  {"inputs": []string{"1"}, "source": "stub://playlist/1", "output_dir": out},
		"missing output dir": {"inputs": []string{"1"}},
		"relative output dir": {
			"inputs": []string{"1"}, "output_dir": "relative/dir",
		},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			callBatchError(t, session, "batch_lyrics", args)
		})
	}
}

func TestBatchStatusFollowsAJob(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	start := callBatch(t, session, "batch_lyrics", map[string]any{
		"inputs":       []string{"1", "2"},
		"platform":     "stub",
		"format":       "lrc",
		"output_dir":   out,
		"wait_seconds": 0,
	})
	if start.JobID == "" {
		t.Fatal("no job id returned")
	}

	status := callBatch(t, session, "batch_status", map[string]any{"job_id": start.JobID, "wait_seconds": 10, "items": 10})
	if status.Status != batchStateDone || status.Succeeded != 2 {
		t.Fatalf("job did not finish: %+v", status)
	}
	if status.JobDir == "" || status.Manifest == "" {
		t.Fatalf("status does not point at the job records: %+v", status)
	}
	if _, err := os.Stat(filepath.Join(status.JobDir, "status.json")); err != nil {
		t.Fatalf("status.json missing: %v", err)
	}

	callBatchError(t, session, "batch_status", map[string]any{"job_id": "no-such-job"})
}

func TestBatchJobCanBeReadFromDisk(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	view := callBatch(t, session, "batch_lyrics", map[string]any{
		"inputs":       []string{"1"},
		"platform":     "stub",
		"format":       "lrc",
		"output_dir":   out,
		"wait_seconds": 10,
	})

	root := filepath.Dir(view.JobDir)
	reloaded, err := readBatchJobView(root, view.JobID, 5, 5)
	if err != nil {
		t.Fatalf("reload job: %v", err)
	}
	if reloaded.Status != batchStateDone || reloaded.Succeeded != 1 {
		t.Fatalf("reloaded job lost its outcome: %+v", reloaded)
	}
	if len(reloaded.Items) != 1 || reloaded.Items[0].Path == "" {
		t.Fatalf("reloaded job lost its item: %+v", reloaded.Items)
	}
}

// playlistStub adds playlist matching on top of the regular stub.
type playlistStub struct {
	*stubPlatform
	prefix   string
	playlist *platform.Playlist
}

func (s playlistStub) MatchPlaylistURL(raw string) (string, bool) {
	if strings.HasPrefix(raw, s.prefix) {
		return strings.TrimPrefix(raw, s.prefix), true
	}
	return "", false
}

func (s playlistStub) GetPlaylist(context.Context, string) (*platform.Playlist, error) {
	if s.playlist == nil {
		return nil, platform.ErrUnsupported
	}
	return s.playlist, nil
}

func TestBatchDownloadExpandsPlaylistAndWritesFiles(t *testing.T) {
	payload := bytes.Repeat([]byte("audio-bytes"), 512)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	tracks := []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")}
	for i := range tracks {
		// No catalogue duration: the anti-preview probe has nothing to compare
		// against, so the test does not depend on ffprobe being installed.
		tracks[i].Duration = 0
	}
	stub := &stubPlatform{
		name:   "stub",
		tracks: tracks,
		info: &platform.DownloadInfo{
			URL:     server.URL + "/song.mp3",
			Format:  "mp3",
			Size:    int64(len(payload)),
			Quality: platform.QualityHigh,
		},
	}
	engine := newTestEngine(t, playlistStub{
		stubPlatform: stub,
		prefix:       "stublist://",
		playlist: &platform.Playlist{
			ID:     "album1",
			Title:  "Album One",
			Tracks: tracks,
		},
	})
	engine.core.DownloadService = download.NewDownloadService(download.DownloadServiceOptions{
		Timeout:    10 * time.Second,
		MaxRetries: 1,
	})

	session := connectTestClient(t, engine)
	out := t.TempDir()

	start := callBatch(t, session, "batch_download", map[string]any{
		"source":       "stublist://album1",
		"output_dir":   out,
		"wait_seconds": 20,
		"concurrency":  2,
	})
	if start.Status != batchStateDone {
		t.Fatalf("status = %q, want done (%+v)", start.Status, start)
	}
	if start.Total != 2 || start.Succeeded != 2 || start.Failed != 0 {
		t.Fatalf("unexpected counters: %+v", start)
	}
	for _, name := range []string{"Artist - First.mp3", "Artist - Second.mp3"} {
		path := filepath.Join(out, "stub", "high", name)
		stat, err := os.Stat(path)
		if err != nil {
			t.Fatalf("expected %s: %v", path, err)
		}
		if stat.Size() != int64(len(payload)) {
			t.Fatalf("%s has %d bytes, want %d", path, stat.Size(), len(payload))
		}
	}
}

func batchManifestLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return 0
	}
	return strings.Count(trimmed, "\n") + 1
}
