package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	lyricpkg "github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectTestClient spins up the real server over the in-memory transport and
// returns a connected client session, so tool registration and schema handling
// are exercised rather than mocked.
func connectTestClient(t *testing.T, engine *Engine) *mcp.ClientSession {
	t.Helper()

	server := NewServer(engine, "test")
	clientTransport, serverTransport := mcp.NewInMemoryTransports()

	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	return session
}

func TestServerRegistersAllTools(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	result, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}

	want := map[string]bool{
		"list_platforms":    false,
		"platform_status":   false,
		"get_settings":      false,
		"update_settings":   false,
		"search_music":      false,
		"get_track":         false,
		"get_artist":        false,
		"get_download_info": false,
		"download_music":    false,
		"get_lyrics":        false,
		"get_playlist":      false,
		"list_episodes":     false,
		"recognize_audio":   false,
	}
	for _, tool := range result.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
		if tool.Description == "" {
			t.Errorf("tool %q has no description", tool.Name)
		}
		if tool.InputSchema == nil {
			t.Errorf("tool %q has no input schema", tool.Name)
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("tool %q is not registered", name)
		}
	}
}

func TestListPlatformsToolReportsCapabilities(t *testing.T) {
	stub := &stubPlatform{name: "stub"}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "list_platforms",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool returned an error: %v", call.Content)
	}

	text := firstText(t, call)
	var out struct {
		Platforms []PlatformView `json:"platforms"`
		Count     int            `json:"count"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, text)
	}
	if out.Count != 1 || len(out.Platforms) != 1 {
		t.Fatalf("platforms = %+v, want the single stub platform", out)
	}
	if !out.Platforms[0].Download || !out.Platforms[0].Search || !out.Platforms[0].Lyrics {
		t.Fatalf("capabilities not reported: %+v", out.Platforms[0])
	}
}

func TestSearchMusicToolReturnsTracks(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "First"), sampleTrack("2", "Second")},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "search_music",
		Arguments: map[string]any{"query": "anything", "platform": "stub", "limit": 1},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool returned an error: %v", call.Content)
	}

	var out SearchMusicOutput
	if err := json.Unmarshal([]byte(firstText(t, call)), &out); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if out.Count != 1 || out.Tracks[0].ID != "1" {
		t.Fatalf("unexpected result: %+v", out)
	}
}

func TestGetLyricsToolRequiresPlatformSupport(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "Song")}}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_lyrics",
		Arguments: map[string]any{"input": "1", "platform": "stub"},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if !call.IsError {
		t.Fatal("expected an error result when the platform has no lyrics")
	}
}

func TestGetLyricsToolRendersLRC(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "Song")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello\n[00:02.00]world"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_lyrics",
		Arguments: map[string]any{"input": "1", "platform": "stub", "format": "lrc"},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool returned an error: %v", call.Content)
	}

	var out LyricsResult
	if err := json.Unmarshal([]byte(firstText(t, call)), &out); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if out.Format != "lrc" || out.LineCount != 2 || !strings.Contains(out.Content, "hello") {
		t.Fatalf("unexpected lyrics result: %+v", out)
	}
}

func TestUnknownToolIsRejected(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "does_not_exist",
		Arguments: map[string]any{},
	}); err == nil {
		t.Fatal("expected the client to reject an unknown tool")
	}
}

func firstText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			return text.Text
		}
	}
	t.Fatalf("no text content in result: %+v", result.Content)
	return ""
}

// download_music has no server-side output directory any more: the schema must
// mark output_dir required so a caller cannot silently write under the MCP
// host's working directory.
func TestDownloadMusicSchemaRequiresOutputDir(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	result, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	for _, tool := range result.Tools {
		if tool.Name != "download_music" {
			continue
		}
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("input schema type = %T", tool.InputSchema)
		}
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["output_dir"]; !ok {
			t.Fatal("output_dir missing from download_music schema")
		}
		required, _ := schema["required"].([]any)
		for _, name := range required {
			if name == "output_dir" {
				return
			}
		}
		t.Fatalf("output_dir not required: %v", schema["required"])
	}
	t.Fatal("download_music not registered")
}

func TestDownloadMusicWithoutOutputDirFails(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "Song")}})
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "download_music",
		Arguments: map[string]any{"input": "1", "platform": "stub"},
	})
	if err == nil && (call == nil || !call.IsError) {
		t.Fatal("expected download_music to fail without output_dir")
	}
}

func TestGetSettingsNoLongerExposesDownloadDir(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_settings",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool returned an error: %v", call.Content)
	}
	text := firstText(t, call)
	if strings.Contains(text, "download_dir") {
		t.Fatalf("get_settings still exposes download_dir: %s", text)
	}
}

// TestSettingsToolsDocumentEverySetting guards the point of listing every
// persistent key in the tool descriptions: a model that never reads config.ini
// must still learn that default_lyric_format (and the rest) exist, what values
// they take, and that changing them is persistent. RuntimeSettings owns the
// list; this test fails when a description forgets one of them.
func TestSettingsToolsDocumentEverySetting(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	result, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	descriptions := make(map[string]string, len(result.Tools))
	for _, tool := range result.Tools {
		descriptions[tool.Name] = tool.Description
	}

	keys := []string{
		"default_platform",
		"fallback_platform",
		"default_quality",
		"default_lyric_format",
		"include_translation",
		"include_roma",
		"cache_dir",
	}
	for _, name := range []string{"get_settings", "update_settings"} {
		desc := descriptions[name]
		if desc == "" {
			t.Fatalf("%s has no description", name)
		}
		for _, key := range keys {
			if !strings.Contains(desc, key) {
				t.Errorf("%s description does not document %q", name, key)
			}
		}
		for _, format := range lyricpkg.SupportedFormats {
			if !strings.Contains(desc, format) {
				t.Errorf("%s description does not list lyric format %q", name, format)
			}
		}
	}
	if !strings.Contains(descriptions["update_settings"], "persist") {
		t.Error("update_settings description does not document persist")
	}
	if !strings.Contains(descriptions["update_settings"], "config.ini") {
		t.Error("update_settings description does not say where values persist")
	}
}
