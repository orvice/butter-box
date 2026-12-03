package admin

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const maxConfigBytes = 1 << 20

var (
	// mcpNameRe matches the server names Pi accepts; Pi skips other entries.
	mcpNameRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	toolNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// piBuiltinTools are Pi's built-in tools in display order, and whether each
// is enabled when settings.json has no defaultTools.
var piBuiltinTools = []struct {
	name    string
	enabled bool
}{
	{"read", true}, {"bash", true}, {"edit", true}, {"write", true},
	{"grep", false}, {"find", false}, {"ls", false}, {"powershell", false},
}

// readPiConfig reads Pi's user-level configuration (<agent-dir>/mcp.json and
// settings.json). Only server names, tool names and enabled flags are
// extracted: decoding targets structs that do not declare URLs, commands,
// arguments, headers or environment, so those values are discarded unread.
// Project-level `.pi` files depend on the session directory and trust, so they
// are not shown. The files are never modified and Pi is never started.
func readPiConfig(getenv func(string) string, home string) PiConfig {
	cfg := PiConfig{MCP: []PiMCPServer{}, Tools: []PiTool{}}
	dir := strings.TrimSpace(getenv("PI_CODING_AGENT_DIR"))
	if dir == "" && home != "" {
		dir = filepath.Join(home, ".pi", "agent")
	}
	if dir == "" {
		cfg.MCPRead, cfg.ToolsRead = ConfigUnreadable, ConfigUnreadable
		return cfg
	}

	cfg.MCP, cfg.MCPRead = readPiMCP(filepath.Join(dir, "mcp.json"))
	cfg.Tools, cfg.ToolsRead = readPiTools(filepath.Join(dir, "settings.json"))
	return cfg
}

func readJSONFile(path string, v any) ConfigRead {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ConfigMissing
		}
		return ConfigUnreadable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes {
		return ConfigUnreadable
	}
	if err := json.Unmarshal(data, v); err != nil {
		return ConfigUnreadable
	}
	return ConfigOK
}

func readPiMCP(path string) ([]PiMCPServer, ConfigRead) {
	var raw struct {
		Servers map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"mcpServers"`
	}
	state := readJSONFile(path, &raw)
	if state != ConfigOK {
		return []PiMCPServer{}, state
	}
	servers := make([]PiMCPServer, 0, len(raw.Servers))
	for name, s := range raw.Servers {
		if !mcpNameRe.MatchString(name) {
			continue
		}
		servers = append(servers, PiMCPServer{Name: name, Enabled: s.Enabled == nil || *s.Enabled})
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	return servers, ConfigOK
}

func readPiTools(path string) ([]PiTool, ConfigRead) {
	var raw struct {
		DefaultTools *[]string `json:"defaultTools"`
	}
	state := readJSONFile(path, &raw)
	switch state {
	case ConfigUnreadable:
		return []PiTool{}, state
	case ConfigMissing:
		// No settings file: Pi uses its defaults.
		return piTools(nil), ConfigMissing
	}
	if raw.DefaultTools == nil {
		return piTools(nil), ConfigOK
	}
	return piTools(raw.DefaultTools), ConfigOK
}

// piTools resolves the configured tool selection the way Pi documents it:
// plain names replace the defaults, `+name` adds and `-name` removes, applied
// in order. nil means defaultTools is unset.
func piTools(configured *[]string) []PiTool {
	enabled := map[string]bool{}
	for _, t := range piBuiltinTools {
		if t.enabled {
			enabled[t.name] = true
		}
	}
	var extras []string
	if configured != nil {
		var plain []string
		for _, entry := range *configured {
			entry = strings.TrimSpace(entry)
			if entry != "" && entry[0] != '+' && entry[0] != '-' {
				plain = append(plain, entry)
			}
		}
		if len(plain) > 0 || len(*configured) == 0 {
			enabled = map[string]bool{}
			for _, n := range plain {
				enabled[n] = true
			}
		}
		for _, entry := range *configured {
			entry = strings.TrimSpace(entry)
			if len(entry) < 2 {
				continue
			}
			switch entry[0] {
			case '+':
				enabled[entry[1:]] = true
			case '-':
				delete(enabled, entry[1:])
			}
		}
	}

	builtin := map[string]bool{}
	tools := make([]PiTool, 0, len(piBuiltinTools)+len(enabled))
	for _, t := range piBuiltinTools {
		builtin[t.name] = true
		on := enabled[t.name]
		// powershell is only worth listing when it is actually selected.
		if t.name == "powershell" && !on {
			continue
		}
		tools = append(tools, PiTool{Name: t.name, Enabled: on})
	}
	for name := range enabled {
		if !builtin[name] && toolNameRe.MatchString(name) {
			extras = append(extras, name)
		}
	}
	sort.Strings(extras)
	for _, name := range extras {
		tools = append(tools, PiTool{Name: name, Enabled: true})
	}
	return tools
}
