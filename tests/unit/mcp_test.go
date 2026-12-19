package unit

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/mcp"
)

func TestMCPServeProtocol(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":4,"method":"unknown/method"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := mcp.Serve(config.DefaultConfig(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("mcp.Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses (notification ignored), got %d:\n%s", len(lines), out.String())
	}
	var toolsResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &toolsResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(toolsResp.Result.Tools) != 8 {
		t.Fatalf("expected 8 MCP tools, got %d", len(toolsResp.Result.Tools))
	}
}

func TestMCPConfigGenerator(t *testing.T) {
	claude := mcp.GenerateClientConfig("claude")
	if !strings.Contains(claude, `"mcpServers"`) || !strings.Contains(claude, `"kinotab"`) {
		t.Fatalf("unexpected claude config: %s", claude)
	}
	codex := mcp.GenerateClientConfig("codex")
	if !strings.Contains(codex, `[mcp_servers.kinotab]`) {
		t.Fatalf("unexpected codex config: %s", codex)
	}
}
