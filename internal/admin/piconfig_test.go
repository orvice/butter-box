package admin

import (
	"encoding/json"
	"strings"
	"testing"
)

func piHome(t *testing.T, files map[string]string) (func(string) string, string) {
	t.Helper()
	home := t.TempDir()
	for name, content := range files {
		writeFile(t, home+"/.pi/agent/"+name, content)
	}
	return envOf(map[string]string{}), home
}

func toolMap(tools []PiTool) map[string]bool {
	m := map[string]bool{}
	for _, tool := range tools {
		m[tool.Name] = tool.Enabled
	}
	return m
}

// Credentials, addresses and commands in the configuration never reach the
// result; only server names and enabled flags do.
func TestReadPiConfigFiltersSensitiveFields(t *testing.T) {
	getenv, home := piHome(t, map[string]string{
		"mcp.json": `{
  "mcpServers": {
    "linear":     {"url": "https://mcp.example.com/secret-path", "headers": {"Authorization": "Bearer ` + secretMarker + `"}},
    "filesystem": {"command": "npx", "args": ["-y", "@scope/server", "--token=` + secretMarker + `"], "env": {"API_KEY": "` + secretMarker + `"}},
    "off-server": {"url": "https://other.example.com", "enabled": false},
    "bad name!":  {"url": "https://skipped.example.com"}
  }
}`,
		"settings.json": `{"defaultTools": ["read", "bash"], "apiToken": "` + secretMarker + `"}`,
	})
	cfg := readPiConfig(getenv, home)

	if cfg.MCPRead != ConfigOK || cfg.ToolsRead != ConfigOK {
		t.Fatalf("reads = %q %q", cfg.MCPRead, cfg.ToolsRead)
	}
	var names []string
	for _, s := range cfg.MCP {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "filesystem,linear,off-server" {
		t.Errorf("MCP names = %v (sorted, invalid names skipped)", names)
	}
	enabled := map[string]bool{}
	for _, s := range cfg.MCP {
		enabled[s.Name] = s.Enabled
	}
	if !enabled["linear"] || !enabled["filesystem"] || enabled["off-server"] {
		t.Errorf("enabled flags = %v", enabled)
	}

	data, _ := json.Marshal(cfg)
	for _, leak := range []string{secretMarker, "example.com", "secret-path", "npx", "@scope", "Authorization", "API_KEY", "skipped"} {
		if strings.Contains(string(data), leak) {
			t.Errorf("result leaks %q: %s", leak, data)
		}
	}
}

func TestReadPiConfigEmptyAndMissing(t *testing.T) {
	// No files at all: no MCP configuration, default tools.
	getenv, home := piHome(t, nil)
	cfg := readPiConfig(getenv, home)
	if cfg.MCPRead != ConfigMissing || len(cfg.MCP) != 0 {
		t.Errorf("missing mcp.json: %q %v", cfg.MCPRead, cfg.MCP)
	}
	if cfg.ToolsRead != ConfigMissing {
		t.Errorf("missing settings.json: %q", cfg.ToolsRead)
	}
	if got := toolMap(cfg.Tools); !got["read"] || !got["bash"] || !got["edit"] || !got["write"] || got["grep"] {
		t.Errorf("default tools = %v", got)
	}

	// An empty server list is "no MCP configuration", not an error.
	getenv, home = piHome(t, map[string]string{"mcp.json": `{"mcpServers": {}}`})
	cfg = readPiConfig(getenv, home)
	if cfg.MCPRead != ConfigOK || len(cfg.MCP) != 0 || cfg.MCP == nil {
		t.Errorf("empty mcpServers: %q %#v", cfg.MCPRead, cfg.MCP)
	}
}

func TestReadPiConfigUnreadable(t *testing.T) {
	getenv, home := piHome(t, map[string]string{
		"mcp.json":      `{"mcpServers": {"x": ` + secretMarker, // truncated JSON containing a secret
		"settings.json": `not json ` + secretMarker,
	})
	cfg := readPiConfig(getenv, home)
	if cfg.MCPRead != ConfigUnreadable || cfg.ToolsRead != ConfigUnreadable {
		t.Fatalf("reads = %q %q", cfg.MCPRead, cfg.ToolsRead)
	}
	if len(cfg.MCP) != 0 || len(cfg.Tools) != 0 {
		t.Errorf("unreadable config produced data: %+v", cfg)
	}
	data, _ := json.Marshal(cfg)
	if strings.Contains(string(data), secretMarker) {
		t.Errorf("parse failure leaked file content: %s", data)
	}

	// Without a home directory nothing can be read.
	cfg = readPiConfig(envOf(nil), "")
	if cfg.MCPRead != ConfigUnreadable || cfg.ToolsRead != ConfigUnreadable {
		t.Errorf("no home: %q %q", cfg.MCPRead, cfg.ToolsRead)
	}
}

func TestPiAgentDirOverride(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home+"/custom/mcp.json", `{"mcpServers":{"only-here":{}}}`)
	cfg := readPiConfig(envOf(map[string]string{"PI_CODING_AGENT_DIR": home + "/custom"}), home)
	if len(cfg.MCP) != 1 || cfg.MCP[0].Name != "only-here" || !cfg.MCP[0].Enabled {
		t.Errorf("MCP = %+v", cfg.MCP)
	}
}

// defaultTools follows Pi's documented rules: plain names replace the
// defaults, +name adds, -name removes, applied in order.
func TestPiToolSelection(t *testing.T) {
	list := func(v ...string) *[]string { return &v }
	tests := []struct {
		name string
		in   *[]string
		on   []string
		off  []string
	}{
		{"unset uses the defaults", nil, []string{"read", "bash", "edit", "write"}, []string{"grep", "find", "ls"}},
		{"plain names replace", list("read", "grep"), []string{"read", "grep"}, []string{"bash", "edit", "write"}},
		{"empty disables built-ins", list(), nil, []string{"read", "bash", "edit", "write"}},
		{"+/- changes the inherited set", list("-bash", "+grep", "+powershell"), []string{"read", "edit", "write", "grep", "powershell"}, []string{"bash"}},
		{"extension tool", list("read", "+codemode"), []string{"read", "codemode"}, []string{"bash"}},
		{"order matters", list("read", "+bash", "-bash"), []string{"read"}, []string{"bash"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toolMap(piTools(tc.in))
			for _, n := range tc.on {
				if !got[n] {
					t.Errorf("%s should be enabled: %v", n, got)
				}
			}
			for _, n := range tc.off {
				if on, listed := got[n]; listed && on {
					t.Errorf("%s should be disabled: %v", n, got)
				}
			}
		})
	}
	// Unsafe names from a hand-edited file are not displayed.
	got := toolMap(piTools(list("read", "<script>alert(1)</script>")))
	for name := range got {
		if strings.ContainsAny(name, "<>") {
			t.Errorf("unsafe tool name displayed: %q", name)
		}
	}
}
