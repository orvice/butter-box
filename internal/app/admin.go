package app

import (
	"net/http"

	"github.com/orvice/butter-box/internal/admin"
	"github.com/orvice/butter-box/internal/linear"
)

// Box MCP surface shown on the admin page. TestBoxMCPSurfaceMatchesServer
// keeps these in step with what NewMCPServer registers.
var (
	boxMCPTools   = []string{"ReadFile", "WriteFile", "ExecCommand"}
	boxMCPPrompts = []string{"exec_task"}
)

// entryPoints records which optional routes this instance registered, so the
// admin page can report them without calling the services.
type entryPoints struct {
	piAPIPath  string // "" when the Pi API is off
	cursorPath string // "" when the Cursor API is off
}

// adminServices describes the five local services from the effective
// configuration and the routes that were actually registered.
func adminServices(cfg *Config, ep entryPoints) []admin.ServiceSpec {
	piWeb := admin.ServiceSpec{
		ID: "pi-web", Name: "Pi Web", Purpose: "浏览器工作台",
		Path: "/", Registered: cfg.PiWeb.Enabled,
	}
	if cfg.PiWeb.Enabled {
		piWeb.LoopbackPort = cfg.PiWeb.Port
	}
	return []admin.ServiceSpec{
		piWeb,
		{
			ID: "pi-api", Name: "Pi API", Purpose: "供其他应用调用 Pi 会话",
			Path: ep.piAPIPath, Registered: ep.piAPIPath != "", Auth: admin.AuthBearer,
		},
		{
			ID: "box-mcp", Name: "Box MCP", Purpose: "供其他 Agent 调用本机工具",
			Path: cfg.HTTPPath, Registered: true, Auth: admin.AuthBearer,
			BoxMCP: true, BoxTools: boxMCPTools, BoxPrompts: boxMCPPrompts,
		},
		{
			ID: "cursor-api", Name: "Cursor API", Purpose: "供其他应用调用 Cursor 会话",
			Path: ep.cursorPath, Registered: ep.cursorPath != "", Auth: admin.AuthBearer,
		},
		{
			ID: "linear", Name: "Linear Agent", Purpose: "接收 Linear 委派与消息",
			Path: linear.WebhookPath, Registered: cfg.Linear.Enabled, Auth: admin.AuthSignature,
		},
	}
}

// mountAdmin registers /admin and /admin/. They are registered even when
// ADMIN_PASSWORD is unset (as a plain 404) so the Pi Web proxy at "/" never
// receives admin requests. The one exception is a deployment whose MCP path is
// itself /admin or /admin/: that is a valid configuration from before the
// admin page existed, so it keeps its routes and nothing is added (LoadConfig
// refuses the combination once ADMIN_PASSWORD is set).
func mountAdmin(mux *http.ServeMux, cfg *Config, ep entryPoints) {
	if collidesWithAdmin(cfg.HTTPPath) {
		return
	}
	admin.Mount(mux, admin.Options{
		Password:     cfg.Admin.Password,
		PiWebEnabled: cfg.PiWeb.Enabled,
		Source: &admin.Collector{
			Services: adminServices(cfg, ep),
			PiBin:    cfg.PiAPI.Bin,
		},
	})
}
