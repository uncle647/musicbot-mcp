package mcpserver

// The tool list is the entire contract an MCP client sees. A caller injects the
// tool name, its description and its JSON schema into the model's context and
// never reads this repository, so a capability that exists only in Go code is a
// capability no model will ever ask for.
//
// These tests assert the machine-checkable half of that contract: per-call caps
// announced in the schema must equal the constants the handlers enforce, the
// quality and lyric-format vocabularies must be spelled out, every property must
// carry a description, and tools that share a knob (get_lyrics vs batch_lyrics)
// must not drift apart. Prose that is merely nice to have is not asserted here.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	lyricpkg "github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listedTools returns the registered tools keyed by name, as a client sees them.
func listedTools(t *testing.T, session *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()

	result, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	tools := make(map[string]*mcp.Tool, len(result.Tools))
	for _, tool := range result.Tools {
		tools[tool.Name] = tool
	}
	return tools
}

func toolSchema(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()

	schema, ok := tool.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("tool %q input schema type = %T", tool.Name, tool.InputSchema)
	}
	return schema
}

func toolProperties(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()

	props, _ := toolSchema(t, tool)["properties"].(map[string]any)
	return props
}

func toolProperty(t *testing.T, tool *mcp.Tool, name string) map[string]any {
	t.Helper()

	props := toolProperties(t, tool)
	raw, ok := props[name]
	if !ok {
		names := make([]string, 0, len(props))
		for key := range props {
			names = append(names, key)
		}
		t.Fatalf("tool %q has no property %q (has %v)", tool.Name, name, names)
	}
	prop, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("tool %q property %q = %T, want an object", tool.Name, name, raw)
	}
	return prop
}

func propertyDescription(t *testing.T, tool *mcp.Tool, name string) string {
	t.Helper()

	desc, _ := toolProperty(t, tool, name)["description"].(string)
	return desc
}

func requiredProperties(t *testing.T, tool *mcp.Tool) []string {
	t.Helper()

	raw, _ := toolSchema(t, tool)["required"].([]any)
	required := make([]string, 0, len(raw))
	for _, entry := range raw {
		if name, ok := entry.(string); ok {
			required = append(required, name)
		}
	}
	return required
}

// TestEveryToolInputIsDocumented fails when a tool or one of its parameters
// reaches the client with no explanation, which is how a knob ends up existing
// but never being used.
func TestEveryToolInputIsDocumented(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	if len(tools) == 0 {
		t.Fatal("no tools registered")
	}
	for name, tool := range tools {
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("tool %q has no description", name)
			continue
		}
		props := toolProperties(t, tool)
		for property, raw := range props {
			prop, ok := raw.(map[string]any)
			if !ok {
				t.Errorf("tool %q property %q = %T, want an object", name, property, raw)
				continue
			}
			desc, _ := prop["description"].(string)
			if strings.TrimSpace(desc) == "" {
				t.Errorf("tool %q property %q has no description: a caller cannot learn what it does", name, property)
			}
		}
		for _, required := range requiredProperties(t, tool) {
			if _, ok := props[required]; !ok {
				t.Errorf("tool %q requires %q but the schema has no such property", name, required)
			}
		}
	}
}

// TestPerCallCapsMatchTheHandlers keeps the announced batch limits equal to the
// constants splitBatchInput is called with. A schema that promises more than the
// handler accepts turns a valid-looking request into an error.
func TestPerCallCapsMatchTheHandlers(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	cases := []struct {
		tool  string
		limit int
	}{
		{"get_track", trackBatchLimit},
		{"get_download_info", downloadInfoBatchLimit},
		{"get_lyrics", lyricsBatchLimit},
	}
	announced := regexp.MustCompile(`max (\d+) per call`)
	for _, tc := range cases {
		tool, ok := tools[tc.tool]
		if !ok {
			t.Errorf("tool %q is not registered", tc.tool)
			continue
		}
		for source, text := range map[string]string{
			"description": tool.Description,
			"input field": propertyDescription(t, tool, "input"),
		} {
			match := announced.FindStringSubmatch(text)
			if match == nil {
				t.Errorf("%s of %q does not announce a per-call cap", source, tc.tool)
				continue
			}
			got, err := strconv.Atoi(match[1])
			if err != nil {
				t.Errorf("%s of %q has an unreadable cap %q", source, tc.tool, match[1])
				continue
			}
			if got != tc.limit {
				t.Errorf("%s of %q announces max %d per call, the handler accepts %d", source, tc.tool, got, tc.limit)
			}
		}
		// The server instructions summarise the caps once for every tool, so
		// they are checked by pairing the number with the tool name.
		if want := fmt.Sprintf("%d for %s", tc.limit, tc.tool); !strings.Contains(serverInstructions, want) {
			t.Errorf("server instructions do not announce %q", want)
		}
	}
}

// TestQualityVocabularyIsDocumented makes sure every accepted quality spelling
// reaches the client on every tool that takes one, including the settings tool
// that fixes the default.
func TestQualityVocabularyIsDocumented(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	qualities := []platform.Quality{
		platform.QualityStandard,
		platform.QualityHigh,
		platform.QualityLossless,
		platform.QualityHiRes,
		platform.QualityAtmos,
	}
	fields := map[string]string{
		"download_music":    "quality",
		"get_download_info": "quality",
		"batch_download":    "quality",
		"update_settings":   "default_quality",
	}
	for name, property := range fields {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tool %q is not registered", name)
			continue
		}
		desc := propertyDescription(t, tool, property)
		for _, quality := range qualities {
			if !strings.Contains(desc, quality.String()) {
				t.Errorf("%s.%s does not list quality %q", name, property, quality.String())
			}
		}
	}
}

// TestLyricFormatsAreDocumented guards the format list the way
// TestSettingsToolsDocumentEverySetting guards the settings list: a format added
// to the lyric package must show up in both lyric tools, or callers will not know
// they can ask for it.
func TestLyricFormatsAreDocumented(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	formats := append([]string{}, lyricpkg.SupportedFormats...)
	formats = append(formats, "raw")
	for _, name := range []string{"get_lyrics", "batch_lyrics"} {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tool %q is not registered", name)
			continue
		}
		desc := propertyDescription(t, tool, "format")
		for _, format := range formats {
			if !strings.Contains(desc, format) {
				t.Errorf("%s.format does not list %q", name, format)
			}
		}
	}
}

// TestBatchLyricsKeepsGetLyricsKnobs fails when the batch tool silently drops a
// lyric option the single-call tool exposes — the shape of bug where a caller
// can do something in one path but not the other.
func TestBatchLyricsKeepsGetLyricsKnobs(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	single, ok := tools["get_lyrics"]
	if !ok {
		t.Fatal("get_lyrics is not registered")
	}
	batch, ok := tools["batch_lyrics"]
	if !ok {
		t.Fatal("batch_lyrics is not registered")
	}

	for _, property := range []string{"format", "include_translation", "include_roma", "roma_first", "filename", "platform"} {
		if _, ok := toolProperties(t, single)[property]; !ok {
			t.Errorf("get_lyrics has no %q", property)
		}
		if _, ok := toolProperties(t, batch)[property]; !ok {
			t.Errorf("batch_lyrics has no %q although get_lyrics does", property)
		}
	}
}

// TestOutputDirIsRequiredWhereItIsMandated: a tool that writes to disk must not
// let a caller forget the destination and fall back to a server-side directory.
func TestOutputDirIsRequiredWhereItIsMandated(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	for _, name := range []string{"download_music", "get_lyrics", "batch_lyrics", "batch_download"} {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tool %q is not registered", name)
			continue
		}
		if _, ok := toolProperties(t, tool)["output_dir"]; !ok {
			t.Errorf("%s has no output_dir", name)
			continue
		}
		if !containsString(requiredProperties(t, tool), "output_dir") {
			t.Errorf("%s does not mark output_dir required", name)
		}
		for _, required := range requiredProperties(t, tool) {
			if required == "" {
				t.Errorf("%s has an empty required entry", name)
			}
		}
	}
}

// TestResolveTraceIsExplained checks that the one invented output vocabulary
// (resolved_by) is spelled out where a caller first meets it.
func TestResolveTraceIsExplained(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	tools := listedTools(t, connectTestClient(t, engine))

	tool, ok := tools["get_track"]
	if !ok {
		t.Fatal("get_track is not registered")
	}
	if !strings.Contains(tool.Description, "resolved_by") {
		t.Fatal("get_track description does not mention resolved_by")
	}
	for _, value := range []string{"url", "text", "id", "search"} {
		if !strings.Contains(resolvedByDoc, value) {
			t.Errorf("resolvedByDoc does not explain %q", value)
		}
	}
	if !strings.Contains(tool.Description, resolvedByDoc) {
		t.Error("get_track does not include the shared resolved_by explanation")
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
