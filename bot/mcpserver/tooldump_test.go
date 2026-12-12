package mcpserver

// A dump of everything a client receives when it initialises this server: the
// initialize instructions and the full tools/list payload (descriptions plus the
// generated JSON schema). It exists so a documentation audit can read what the
// model actually gets instead of inferring it from this package's source.
//
// Gated because it writes a file: run
//
//	MCP_DUMP_TOOLS=1 go test ./bot/mcpserver -run TestDumpToolListSnapshot -v
//
// to regenerate out/mcp-tools.json.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDumpToolListSnapshot(t *testing.T) {
	if os.Getenv("MCP_DUMP_TOOLS") == "" {
		t.Skip("set MCP_DUMP_TOOLS=1 to regenerate out/mcp-tools.json")
	}

	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}

	snapshot := struct {
		Instructions string `json:"instructions"`
		Tools        []any  `json:"tools"`
	}{Instructions: session.InitializeResult().Instructions}
	for _, tool := range tools.Tools {
		snapshot.Tools = append(snapshot.Tools, tool)
	}

	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	out := filepath.Join("..", "..", "..", "out", "mcp-tools.json")
	if err := os.WriteFile(out, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", out, err)
	}
	t.Logf("wrote %s (%d bytes)", out, len(data))
}
