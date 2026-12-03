package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/orvice/butter-box/internal/admin"
)

// The admin page lists what NewMCPServer really registers; this keeps the
// two lists from drifting apart.
func TestBoxMCPSurfaceMatchesServer(t *testing.T) {
	cfg := &Config{Root: t.TempDir(), Shell: "bash"}
	server := NewMCPServer(cfg)

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	var tools, prompts []string
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, tool.Name)
	}
	for p, err := range session.Prompts(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		prompts = append(prompts, p.Name)
	}
	if !sameSet(tools, boxMCPTools) {
		t.Errorf("server tools %v != admin list %v", tools, boxMCPTools)
	}
	if !sameSet(prompts, boxMCPPrompts) {
		t.Errorf("server prompts %v != admin list %v", prompts, boxMCPPrompts)
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestAdminServicesFromConfig(t *testing.T) {
	byID := func(specs []admin.ServiceSpec) map[string]admin.ServiceSpec {
		m := map[string]admin.ServiceSpec{}
		for _, s := range specs {
			m[s.ID] = s
		}
		return m
	}

	// Everything off except the always-on Box MCP.
	cfg := &Config{HTTPPath: "/mcp"}
	specs := adminServices(cfg, entryPoints{})
	if len(specs) != 5 {
		t.Fatalf("want 5 services, got %d", len(specs))
	}
	got := byID(specs)
	for _, id := range []string{"pi-web", "pi-api", "cursor-api", "linear"} {
		if got[id].Registered {
			t.Errorf("%s should not be registered", id)
		}
	}
	if box := got["box-mcp"]; !box.Registered || box.Path != "/mcp" || box.Auth != admin.AuthBearer || !box.BoxMCP {
		t.Errorf("box-mcp = %+v", box)
	}
	if got["pi-web"].LoopbackPort != 0 {
		t.Error("a disabled Pi Web must not be probed")
	}

	// Everything on, with custom MCP path and port.
	cfg = &Config{
		HTTPPath: "/custom-mcp",
		PiWeb:    PiWebConfig{Enabled: true, Port: 31000},
		Linear:   LinearConfig{Enabled: true},
	}
	got = byID(adminServices(cfg, entryPoints{piAPIPath: "/butterbox.pi.v1.PiService/", cursorPath: "/butterbox.cursor.v1.CursorService/"}))
	if !got["pi-web"].Registered || got["pi-web"].LoopbackPort != 31000 {
		t.Errorf("pi-web = %+v", got["pi-web"])
	}
	if !got["pi-api"].Registered || got["pi-api"].Path != "/butterbox.pi.v1.PiService/" {
		t.Errorf("pi-api = %+v", got["pi-api"])
	}
	if !got["cursor-api"].Registered || got["cursor-api"].Auth != admin.AuthBearer {
		t.Errorf("cursor-api = %+v", got["cursor-api"])
	}
	if !got["linear"].Registered || got["linear"].Auth != admin.AuthSignature {
		t.Errorf("linear = %+v", got["linear"])
	}
	if got["box-mcp"].Path != "/custom-mcp" {
		t.Errorf("box-mcp path = %q", got["box-mcp"].Path)
	}
}

type routeFixture struct {
	mux      *http.ServeMux
	piWeb    *atomic.Int32
	mcpHits  *atomic.Int32
	piWebURL string
}

// newRoutes wires the real route registration against a fake pi-web backend.
func newRoutes(t *testing.T, cfg *Config, piWebEnabled bool) *routeFixture {
	t.Helper()
	var piWebHits, mcpHits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		piWebHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized) // pi-web wants its own Basic auth
	}))
	t.Cleanup(backend.Close)

	u, _ := url.Parse(backend.URL)
	port, _ := strconv.Atoi(u.Port())
	cfg.PiWeb = PiWebConfig{Enabled: piWebEnabled, Port: port, Password: "pi-web-password"}
	cfg.Token = "box-token"
	if cfg.HTTPPath == "" {
		cfg.HTTPPath = "/mcp"
	}
	cfg.Root = t.TempDir()

	mux := http.NewServeMux()
	registerCoreRoutes(mux, cfg, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mcpHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	mountAdmin(mux, cfg, entryPoints{})
	return &routeFixture{mux: mux, piWeb: &piWebHits, mcpHits: &mcpHits, piWebURL: backend.URL}
}

func (f *routeFixture) get(path string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

// With ADMIN_PASSWORD unset, /admin is closed and never reaches Pi Web, even
// when Pi Web is enabled and has a password of its own.
func TestAdminClosedWithoutAdminPassword(t *testing.T) {
	f := newRoutes(t, &Config{Admin: AdminConfig{}}, true)
	for _, path := range []string{"/admin", "/admin/", "/admin/api/status", "/admin/assets/admin.css", "/admin/login"} {
		if rec := f.get(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
	if n := f.piWeb.Load(); n != 0 {
		t.Errorf("%d admin requests were proxied to Pi Web", n)
	}
	// Pi Web's own login is not an admin credential.
	if rec := f.get("/admin/api/status", "Authorization", "Basic cGk6cGktd2ViLXBhc3N3b3Jk"); rec.Code != http.StatusNotFound {
		t.Errorf("Pi Web credentials on /admin = %d", rec.Code)
	}
	if f.piWeb.Load() != 0 {
		t.Error("request leaked to Pi Web")
	}
}

// Existing routes keep their behavior whether or not admin is enabled.
func TestExistingRoutesUnchanged(t *testing.T) {
	for _, adminPassword := range []string{"", "admin-pass"} {
		cfg := &Config{Admin: AdminConfig{Password: adminPassword}}
		f := newRoutes(t, cfg, true)

		if rec := f.get("/healthz"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
			t.Errorf("admin=%q: /healthz = %d %s", adminPassword, rec.Code, rec.Body)
		}
		if rec := f.get("/mcp"); rec.Code != http.StatusUnauthorized || f.mcpHits.Load() != 0 {
			t.Errorf("admin=%q: /mcp without token = %d (hits %d)", adminPassword, rec.Code, f.mcpHits.Load())
		}
		if rec := f.get("/mcp", "Authorization", "Bearer box-token"); rec.Code != http.StatusOK || f.mcpHits.Load() != 1 {
			t.Errorf("admin=%q: /mcp with token = %d", adminPassword, rec.Code)
		}
		before := f.piWeb.Load()
		for _, path := range []string{"/", "/some/pi/web/path"} {
			if rec := f.get(path); rec.Code != http.StatusUnauthorized {
				t.Errorf("admin=%q: %s = %d, want pi-web's 401", adminPassword, path, rec.Code)
			}
		}
		if got := f.piWeb.Load() - before; got != 2 {
			t.Errorf("admin=%q: Pi Web received %d proxied requests, want 2", adminPassword, got)
		}
	}
}

func TestAdminOpensWithPasswordAndStaysIndependent(t *testing.T) {
	cfg := &Config{Admin: AdminConfig{Password: "admin-pass"}}
	f := newRoutes(t, cfg, true)

	rec := f.get("/admin/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "管理密码") {
		t.Fatalf("/admin/ = %d", rec.Code)
	}
	if rec := f.get("/admin"); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/admin/" {
		t.Errorf("/admin = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	// Neither the box token nor Pi Web's password opens the status API.
	for _, h := range [][]string{
		{"Authorization", "Bearer box-token"},
		{"Authorization", "Basic cGk6cGktd2ViLXBhc3N3b3Jk"},
	} {
		if rec := f.get("/admin/api/status", h...); rec.Code != http.StatusUnauthorized {
			t.Errorf("%v on /admin/api/status = %d", h, rec.Code)
		}
	}
	if f.piWeb.Load() != 0 {
		t.Error("admin requests reached Pi Web")
	}

	// Logging in with the Pi Web password fails; the admin password works.
	post := func(password string) int {
		req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(url.Values{"password": {password}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := post("pi-web-password"); got != http.StatusUnauthorized {
		t.Errorf("Pi Web password on admin login = %d", got)
	}
	if got := post("box-token"); got != http.StatusUnauthorized {
		t.Errorf("MCP token on admin login = %d", got)
	}
	if got := post("admin-pass"); got != http.StatusSeeOther {
		t.Errorf("admin password on admin login = %d", got)
	}
}

// A refresh runs against the real collector without contacting anything but
// the loopback Pi Web port, and returns no secrets.
func TestAdminRefreshUsesOnlyLocalObservations(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no CLIs installed
	t.Setenv("MCP_AUTH_TOKEN", "secret-box-token")
	t.Setenv("ADMIN_PASSWORD", "admin-pass")

	cfg := &Config{Admin: AdminConfig{Password: "admin-pass"}}
	f := newRoutes(t, cfg, true)

	login := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("password=admin-pass"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lrec := httptest.NewRecorder()
	f.mux.ServeHTTP(lrec, login)
	cookies := lrec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login failed: %d", lrec.Code)
	}

	before := f.piWeb.Load()
	req := httptest.NewRequest(http.MethodPost, "/admin/refresh", nil)
	req.AddCookie(cookies[0])
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh = %d %s", rec.Code, body)
	}
	if got := f.piWeb.Load() - before; got != 1 {
		t.Errorf("Pi Web backend saw %d probe requests, want exactly 1", got)
	}
	for _, want := range []string{"未安装", "入口要求认证", "未发现入口", "Pi Web"} {
		if !strings.Contains(body, want) {
			t.Errorf("refresh body missing %q", want)
		}
	}
	for _, leak := range []string{"secret-box-token", "admin-pass", "pi-web-password"} {
		if strings.Contains(body, leak) {
			t.Errorf("refresh body leaks %q", leak)
		}
	}
}

// A deployment that already serves MCP at /admin or /admin/ keeps working
// while ADMIN_PASSWORD is unset: no route is added and nothing panics.
func TestLegacyMCPPathAtAdminStillWorks(t *testing.T) {
	for _, path := range []string{"/admin", "/admin/"} {
		f := newRoutes(t, &Config{HTTPPath: path}, true)

		if rec := f.get(path); rec.Code != http.StatusUnauthorized || f.mcpHits.Load() != 0 {
			t.Errorf("%s without token = %d", path, rec.Code)
		}
		if rec := f.get(path, "Authorization", "Bearer box-token"); rec.Code != http.StatusOK || f.mcpHits.Load() != 1 {
			t.Errorf("%s with token = %d (hits %d)", path, rec.Code, f.mcpHits.Load())
		}
		if f.piWeb.Load() != 0 {
			t.Errorf("%s: MCP requests were proxied to Pi Web", path)
		}
	}
	// A longer MCP path under /admin/ coexists with the (enabled) admin page.
	f := newRoutes(t, &Config{HTTPPath: "/admin/mcp", Admin: AdminConfig{Password: "admin-pass"}}, true)
	if rec := f.get("/admin/mcp", "Authorization", "Bearer box-token"); rec.Code != http.StatusOK || f.mcpHits.Load() != 1 {
		t.Errorf("/admin/mcp with token = %d", rec.Code)
	}
	if rec := f.get("/admin/"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "管理密码") {
		t.Errorf("/admin/ = %d", rec.Code)
	}
}
