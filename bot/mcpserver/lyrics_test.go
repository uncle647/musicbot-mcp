package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	lyricpkg "github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sampleLyricPayload carries every side-track a format might need, so a render
// test can be applied to all of them without special-casing.
func sampleLyricPayload() lyricpkg.Payload {
	return lyricpkg.Payload{
		Lyric:       "[00:01.00]hello\n[00:02.50]world",
		Translation: "[00:01.00]你好\n[00:02.50]世界",
		Roma:        "[00:01.00]haro\n[00:02.50]waarudo",
	}
}

// The tool description is generated from lyric.SupportedFormats, but the JSON
// schema tag is a compile-time literal. This keeps the two honest.
func TestLyricsFormatDocCoversAllSupportedFormats(t *testing.T) {
	field, ok := reflect.TypeOf(GetLyricsInput{}).FieldByName("Format")
	if !ok {
		t.Fatal("GetLyricsInput has no Format field")
	}
	doc := field.Tag.Get("jsonschema")
	if doc == "" {
		t.Fatal("Format field has no jsonschema description")
	}
	for _, format := range lyricpkg.SupportedFormats {
		if !strings.Contains(doc, format) {
			t.Errorf("format %q is supported by bot/lyric but missing from the tool schema: %s", format, doc)
		}
	}
}

func TestLyricsFormatListMatchesLyricPackage(t *testing.T) {
	list := lyricFormatList()
	for _, format := range lyricpkg.SupportedFormats {
		if !strings.Contains(list, format) {
			t.Errorf("lyricFormatList() is missing %q: %s", format, list)
		}
	}
}

func TestEverySupportedFormatRenders(t *testing.T) {
	payload := sampleLyricPayload()
	for _, format := range lyricpkg.SupportedFormats {
		rendered := lyricpkg.Convert(payload, format, lyricpkg.Options{})
		if strings.TrimSpace(rendered) == "" {
			t.Errorf("format %q rendered nothing", format)
		}
	}
}

// SPL is one of the formats that merges the translation track by default. The
// MCP layer used to pass a concrete false here, which silently dropped the
// translation from every SPL/ASS/TTML/LQE/AMJSON document.
func TestIncludeTranslationFallsBackToFormatDefault(t *testing.T) {
	payload := sampleLyricPayload()

	defaulted := lyricpkg.Convert(payload, "spl", lyricpkg.Options{})
	if !strings.Contains(defaulted, "你好") {
		t.Fatalf("spl should merge the translation by default, got:\n%s", defaulted)
	}

	off := false
	suppressed := lyricpkg.Convert(payload, "spl", lyricpkg.Options{IncludeTranslation: &off})
	if strings.Contains(suppressed, "你好") {
		t.Fatalf("explicit include_translation=false should drop the translation, got:\n%s", suppressed)
	}

	// A format whose default is "no translation" must stay that way when the
	// caller says nothing.
	plain := lyricpkg.Convert(payload, "lrc", lyricpkg.Options{})
	if strings.Contains(plain, "你好") {
		t.Fatalf("lrc should not merge the translation by default, got:\n%s", plain)
	}
}

func TestGetLyricsToolWritesSPLFile(t *testing.T) {
	stub := &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "Song")},
		lyrics: &platform.Lyrics{
			Plain:       "[00:01.00]hello\n[00:02.50]world",
			Translation: "[00:01.00]你好\n[00:02.50]世界",
		},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)
	out := t.TempDir()

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_lyrics",
		Arguments: map[string]any{"input": "1", "platform": "stub", "format": "spl", "output_dir": out},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool returned an error: %v", call.Content)
	}

	text := firstText(t, call)
	var result GetLyricsOutput
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Count != 1 || result.Saved != 1 || len(result.Results) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	item := result.Results[0]
	if item.Format != "spl" || item.Extension != "spl" {
		t.Fatalf("format/extension = %q/%q, want spl/spl", item.Format, item.Extension)
	}
	if item.Path == "" {
		t.Fatal("no file path was reported")
	}
	data, err := os.ReadFile(item.Path)
	if err != nil {
		t.Fatalf("read lyric file %q: %v", item.Path, err)
	}
	if !strings.Contains(string(data), "你好") {
		t.Fatalf("spl output should carry the translation by default:\n%s", data)
	}
	// The document is the file's payload, not the tool's: a batch caller must be
	// able to read files instead of transcribing results.
	if strings.Contains(text, "你好") || strings.Contains(text, `"content"`) {
		t.Fatalf("get_lyrics returned the lyric text in its result:\n%s", text)
	}
}

// has_translation must describe documentation the client can actually get, not
// whether the provider filled the raw field. Some catalogues put free text (no
// time tags) in the translation slot — netease does this for many Chinese pop
// tracks — and "trans" then renders empty. Reporting true there sends clients
// chasing a document that does not exist.
func TestHasTranslationReflectsRenderableContent(t *testing.T) {
	newEngine := func(lyrics *platform.Lyrics) *Engine {
		return newTestEngine(t, &stubPlatform{
			name:   "stub",
			tracks: []platform.Track{sampleTrack("1", "Song")},
			lyrics: lyrics,
		})
	}

	unrenderable, err := newEngine(&platform.Lyrics{
		Plain:       "[00:01.00]hello",
		Translation: "暂无翻译（纯音乐）",
	}).Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: "lrc"})
	if err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if unrenderable.HasTranslation {
		t.Fatalf("a translation without time tags renders nothing, so it must not be advertised: %+v", unrenderable)
	}

	renderable, err := newEngine(&platform.Lyrics{
		Plain:       "[00:01.00]hello",
		Translation: "[00:01.00]你好",
	}).Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: "lrc"})
	if err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if !renderable.HasTranslation {
		t.Fatal("an LRC-shaped translation should be reported as usable")
	}
}

// A catalogue that serves tagless plain text (kuwo does) cannot render any
// timing-dependent format. The error must name a format that does work rather
// than just repeating the requested one.
func TestTaglessLyricsExplainWhichFormatsWork(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "Song")},
		lyrics: &platform.Lyrics{Plain: "词：某人\n曲：某人\n故事的小黄花"},
	})

	_, err := engine.Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: "spl"})
	if err == nil {
		t.Fatal("expected spl to fail on tagless lyrics")
	}
	if !strings.Contains(err.Error(), "no time codes") {
		t.Fatalf("error should explain the missing timeline, got: %v", err)
	}
	for _, hint := range []string{"txt", "raw", "lrc"} {
		if !strings.Contains(err.Error(), hint) {
			t.Errorf("error should point at %q, got: %v", hint, err)
		}
	}

	for _, format := range []string{"txt", "raw", "lrc"} {
		result, err := engine.Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: format})
		if err != nil {
			t.Fatalf("format %q should work on tagless lyrics: %v", format, err)
		}
		if !strings.Contains(result.Content, "故事的小黄花") {
			t.Fatalf("format %q lost the text: %+v", format, result)
		}
	}
}
