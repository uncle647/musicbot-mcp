package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func callGetTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	if result.IsError {
		t.Fatalf("%s returned an error: %v", name, result.Content)
	}
	return firstText(t, result)
}

func callGetToolError(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err == nil && (result == nil || !result.IsError) {
		t.Fatalf("%s unexpectedly succeeded", name)
	}
}

func TestSplitBatchInput(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"newlines", "1\n2\n3"},
		{"semicolons", "1; 2 ;3"},
		{"commas", "1, 2, 3"},
		{"full-width", "1；2，3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items, err := splitBatchInput(tc.raw, 10)
			if err != nil {
				t.Fatalf("split: %v", err)
			}
			if len(items) != 3 || items[0] != "1" || items[2] != "3" {
				t.Fatalf("items = %v, want 1..3", items)
			}
		})
	}

	items, err := splitBatchInput(" 1 \n\n 1 \n2\n", 10)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if len(items) != 2 || items[0] != "1" || items[1] != "2" {
		t.Fatalf("blanks/duplicates not dropped: %v", items)
	}

	if _, err := splitBatchInput("1\n2", 2); err != nil {
		t.Fatalf("a list exactly at the cap must be accepted: %v", err)
	}
	if _, err := splitBatchInput("1\n2\n3", 2); err == nil {
		t.Fatal("expected the cap to be enforced")
	}
	if _, err := splitBatchInput(" \n , ; ", 10); err == nil {
		t.Fatal("expected an empty input to be rejected")
	}
}

func TestGetTrackAcceptsMultipleInputs(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	text := callGetTool(t, session, "get_track", map[string]any{"input": "1\n2", "platform": "stub"})
	var out GetTrackOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, text)
	}
	if out.Count != 2 || len(out.Results) != 2 {
		t.Fatalf("unexpected result: %+v", out)
	}
	for i, want := range []string{"1", "2"} {
		item := out.Results[i]
		if item.Status != batchItemOK || item.Track == nil || item.Track.ID != want {
			t.Fatalf("result %d = %+v, want track %q", i, item, want)
		}
	}
}

func TestGetTrackReportsPerItemFailure(t *testing.T) {
	stub := &stubPlatform{
		name:      "stub",
		tracks:    []platform.Track{sampleTrack("1", "First")},
		searchErr: errors.New("no catalogue results"),
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	text := callGetTool(t, session, "get_track", map[string]any{"input": "1\nno-such-track", "platform": "stub"})
	var out GetTrackOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, text)
	}
	if out.Count != 2 {
		t.Fatalf("count = %d, want 2", out.Count)
	}
	if out.Results[0].Status != batchItemOK || out.Results[0].Track == nil {
		t.Fatalf("first item should have resolved: %+v", out.Results[0])
	}
	if out.Results[1].Status != batchItemFailed || out.Results[1].Error == "" {
		t.Fatalf("second item should have failed with a reason: %+v", out.Results[1])
	}
}

func TestGetDownloadInfoAcceptsMultipleInputs(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")},
		info: &platform.DownloadInfo{
			URL:     "https://cdn.example.test/song.mp3",
			Format:  "mp3",
			Size:    1024,
			Quality: platform.QualityHigh,
		},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	text := callGetTool(t, session, "get_download_info", map[string]any{"input": "1, 2", "platform": "stub"})
	var out GetDownloadInfoOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, text)
	}
	if out.Count != 2 || len(out.Results) != 2 {
		t.Fatalf("unexpected result: %+v", out)
	}
	for i, item := range out.Results {
		if item.Status != batchItemOK || item.URL != "https://cdn.example.test/song.mp3" {
			t.Fatalf("result %d = %+v", i, item)
		}
	}
}

func TestGetLyricsWritesOneFilePerItem(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello\n[00:02.00]world"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	text := callGetTool(t, session, "get_lyrics", map[string]any{
		"input":      "1\n2",
		"platform":   "stub",
		"format":     "lrc",
		"output_dir": out,
	})
	var result GetLyricsOutput
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode result: %v (%s)", err, text)
	}
	if result.Count != 2 || result.Saved != 2 || result.Skipped != 0 || result.Failed != 0 {
		t.Fatalf("unexpected result: %+v", result)
	}
	for _, name := range []string{"Artist - First.lrc", "Artist - Second.lrc"} {
		path := filepath.Join(out, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("expected %s: %v", path, err)
		}
		if !strings.Contains(string(data), "hello") {
			t.Fatalf("%s does not contain the rendered lyrics:\n%s", path, data)
		}
	}
	// The file is the payload; the tool result must stay small.
	if strings.Contains(text, "hello") || strings.Contains(text, `"content"`) {
		t.Fatalf("get_lyrics leaked the lyric text into its result:\n%s", text)
	}
}

func TestGetLyricsSkipsExistingFilesUnlessOverwrite(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()
	target := filepath.Join(out, "Artist - First.lrc")
	if err := os.WriteFile(target, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("seed target: %v", err)
	}

	text := callGetTool(t, session, "get_lyrics", map[string]any{
		"input": "1", "platform": "stub", "format": "lrc", "output_dir": out,
	})
	var result GetLyricsOutput
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Skipped != 1 || result.Saved != 0 {
		t.Fatalf("existing file was not skipped: %+v", result)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep me" {
		t.Fatalf("existing lyric was modified: %q err=%v", data, err)
	}

	text = callGetTool(t, session, "get_lyrics", map[string]any{
		"input": "1", "platform": "stub", "format": "lrc", "output_dir": out, "overwrite": true,
	})
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Saved != 1 || result.Skipped != 0 {
		t.Fatalf("overwrite did not rewrite the file: %+v", result)
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "hello") {
		t.Fatalf("lyric file was not overwritten: %q err=%v", data, err)
	}
}

func TestGetLyricsHonoursFilenameTemplate(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	callGetTool(t, session, "get_lyrics", map[string]any{
		"input":      "1",
		"platform":   "stub",
		"format":     "lrc",
		"output_dir": out,
		"filename":   "{index} - {artist} - {title}",
	})
	if _, err := os.Stat(filepath.Join(out, "1 - Artist - First.lrc")); err != nil {
		t.Fatalf("template not honoured: %v", err)
	}
}

func TestGetLyricsRejectsOversizedBatch(t *testing.T) {
	stub := &stubPlatform{name: "stub"}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	var builder strings.Builder
	for i := 0; i <= lyricsBatchLimit; i++ {
		if i > 0 {
			builder.WriteByte('\n')
		}
		builder.WriteString(strconv.Itoa(1000 + i))
	}

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_lyrics",
		Arguments: map[string]any{
			"input":      builder.String(),
			"output_dir": t.TempDir(),
		},
	})
	if err == nil && (result == nil || !result.IsError) {
		t.Fatal("expected a batch larger than the cap to be rejected")
	}
	if err != nil {
		return
	}
	if text := firstText(t, result); !strings.Contains(text, strconv.Itoa(lyricsBatchLimit)) {
		t.Fatalf("error does not name the cap: %s", text)
	}
}

func TestGetLyricsRequiresAbsoluteOutputDir(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "First")}}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	callGetToolError(t, session, "get_lyrics", map[string]any{"input": "1", "platform": "stub"})
	callGetToolError(t, session, "get_lyrics", map[string]any{"input": "1", "platform": "stub", "output_dir": "relative/dir"})
}

func TestFileReserverDisambiguatesDifferentTracks(t *testing.T) {
	reserver := newFileReserver()
	first := reserver.reserve("dir", "Artist - Song.lrc", "stub:1")
	second := reserver.reserve("dir", "Artist - Song.lrc", "stub:2")
	again := reserver.reserve("dir", "Artist - Song.lrc", "stub:1")
	if first == second {
		t.Fatalf("two tracks got the same path: %q", first)
	}
	if again != first {
		t.Fatalf("same track did not keep its path: %q vs %q", again, first)
	}
}
