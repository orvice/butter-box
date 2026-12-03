// Package admin implements ButterBox's read-only /admin/ status page.
//
// The page reports local facts only: which entry points this instance
// serves, which agent CLIs are installed and whether local credentials are
// configured, and what Pi's own configuration files say about tools. It never
// calls a remote service, starts a session, runs a tool, or verifies a
// credential, and it never returns credentials or raw command output.
package admin

import (
	"context"
	"time"
)

// Unknown is shown when a value cannot be read reliably from this machine.
const Unknown = "未知"

// AuthState is the local authentication state of a CLI. It describes what is
// configured on this machine, never whether the remote accepts it.
type AuthState string

const (
	AuthConfiguredUnverified AuthState = "configured_unverified"
	AuthNotConfigured        AuthState = "not_configured"
	AuthUnknown              AuthState = "unknown"
	// AuthNone is used for a CLI that is not installed.
	AuthNone AuthState = "none"
)

// Label is the Chinese text shown for the state.
func (a AuthState) Label() string {
	switch a {
	case AuthConfiguredUnverified:
		return "已配置 · 未验证"
	case AuthNotConfigured:
		return "未配置"
	case AuthUnknown:
		return "无法判断"
	default:
		return "—"
	}
}

// EntryState is the locally observed state of a service entry point.
type EntryState string

const (
	// EntryLoginPage means an unauthenticated request was answered with a page
	// that has a password field.
	EntryLoginPage EntryState = "login_page"
	// EntryLoginRedirect means an unauthenticated request was redirected to a
	// login path on this host. The redirect is not followed.
	EntryLoginRedirect EntryState = "login_redirect"
	// EntryResponds means the entry answered 2xx/3xx and nothing more is known
	// about what it served.
	EntryResponds EntryState = "responds"
	// EntryRequiresAuth means the entry point rejects unauthenticated callers.
	// It does not say the service behind it is healthy.
	EntryRequiresAuth EntryState = "requires_auth"
	// EntryNotFound means this instance serves no such entry point. It is not
	// a fault: Cursor CLI may be installed while the Cursor API is off.
	EntryNotFound EntryState = "not_found"
	EntryUnknown  EntryState = "unknown"
)

// Label is the Chinese text shown for the state.
func (e EntryState) Label() string {
	switch e {
	case EntryLoginPage:
		return "登录页可访问"
	case EntryLoginRedirect:
		return "跳转至登录"
	case EntryResponds:
		return "入口响应"
	case EntryRequiresAuth:
		return "入口要求认证"
	case EntryNotFound:
		return "未发现入口"
	default:
		return "无法判断"
	}
}

// CLI groups, in display order.
const (
	GroupAgent   = "Agent CLI"
	GroupService = "服务 CLI"
)

// CLIStatus is one row of the CLI inventory.
type CLIStatus struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Group     string    `json:"group"`
	Installed bool      `json:"installed"`
	Version   string    `json:"version"` // "" when not installed, Unknown when unreadable
	Auth      AuthState `json:"auth"`
	AuthLabel string    `json:"authLabel"`
}

// ServiceStatus is one local service entry point.
type ServiceStatus struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Purpose string     `json:"purpose"`
	Path    string     `json:"path,omitempty"`
	State   EntryState `json:"state"`
	Label   string     `json:"label"`
	// Direction and Tools describe what other agents can do on this box; only
	// the Box MCP entry carries them.
	Direction string   `json:"direction,omitempty"`
	Tools     []string `json:"tools,omitempty"`
	Prompts   []string `json:"prompts,omitempty"`
}

// PiTool is a Pi tool with its configured (not observed) enablement.
type PiTool struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// PiMCPServer is an MCP server Pi is configured to use, by name only.
type PiMCPServer struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// ConfigRead says whether a Pi configuration file could be read.
type ConfigRead string

const (
	ConfigOK         ConfigRead = "ok"
	ConfigMissing    ConfigRead = "missing"
	ConfigUnreadable ConfigRead = "unreadable"
)

// PiConfig is the read-only view of Pi's configuration. It holds names and
// enabled flags only; addresses, commands, arguments and secrets are never
// read into it.
type PiConfig struct {
	// MCP is Pi -> external services (the opposite direction of Box MCP).
	MCP       []PiMCPServer `json:"mcp"`
	MCPRead   ConfigRead    `json:"mcpRead"`
	Tools     []PiTool      `json:"tools"`
	ToolsRead ConfigRead    `json:"toolsRead"`
}

// Attention counts CLI results that deserve a look.
type Attention struct {
	NotInstalled  int `json:"notInstalled"`
	NotConfigured int `json:"notConfigured"`
	Unknown       int `json:"unknown"`
}

// Total is the number of attention items.
func (a Attention) Total() int { return a.NotInstalled + a.NotConfigured + a.Unknown }

// Snapshot is the result of one status check.
type Snapshot struct {
	CheckedAt    time.Time       `json:"checkedAt"`
	Build        string          `json:"build"`
	PiWebVersion string          `json:"piWebVersion"`
	CLIs         []CLIStatus     `json:"clis"`
	Services     []ServiceStatus `json:"services"`
	Pi           PiConfig        `json:"pi"`
	Attention    Attention       `json:"attention"`
}

// Source produces a snapshot. Collect must not have side effects.
type Source interface {
	Collect(ctx context.Context) (*Snapshot, error)
}

// attentionOf counts the CLI results that need attention.
func attentionOf(clis []CLIStatus) Attention {
	var a Attention
	for _, c := range clis {
		switch {
		case !c.Installed:
			a.NotInstalled++
		case c.Auth == AuthNotConfigured:
			a.NotConfigured++
		case c.Auth == AuthUnknown:
			a.Unknown++
		}
	}
	return a
}
