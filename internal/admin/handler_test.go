package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	adminPassword = "correct horse battery staple"
	piWebPassword = "pi-web-password-not-admin"
	boxToken      = "box-bearer-token"
)

// fakeSource returns scripted snapshots; failNext makes the next check fail.
type fakeSource struct {
	mu       sync.Mutex
	failNext bool
	calls    int
	version  string
}

func (f *fakeSource) Collect(context.Context) (*Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failNext {
		return nil, errors.New("boom")
	}
	clis := []CLIStatus{
		{ID: "pi", Name: "Pi", Group: GroupAgent, Installed: true, Version: "v" + f.version, Auth: AuthConfiguredUnverified, AuthLabel: AuthConfiguredUnverified.Label()},
		{ID: "cursor", Name: "Cursor CLI", Group: GroupAgent, Installed: true, Version: "v0.45.11", Auth: AuthNotConfigured, AuthLabel: AuthNotConfigured.Label()},
		{ID: "opencode", Name: "OpenCode", Group: GroupAgent, Installed: true, Version: Unknown, Auth: AuthUnknown, AuthLabel: AuthUnknown.Label()},
		{ID: "glab", Name: "glab", Group: GroupService, Auth: AuthNone, AuthLabel: AuthNone.Label()},
	}
	return &Snapshot{
		CheckedAt:    time.Now(),
		Build:        "v2026.12.02-a4f1",
		PiWebVersion: Unknown,
		CLIs:         clis,
		Services: []ServiceStatus{
			{ID: "box-mcp", Name: "Box MCP", Purpose: "供其他 Agent 调用本机工具", State: EntryRequiresAuth, Label: EntryRequiresAuth.Label(),
				Direction: "其他 Agent → 这台 Box", Tools: []string{"ReadFile", "WriteFile", "ExecCommand"}, Prompts: []string{"exec_task"}},
			{ID: "cursor-api", Name: "Cursor API", Purpose: "供其他应用调用 Cursor 会话", State: EntryNotFound, Label: EntryNotFound.Label()},
		},
		Pi: PiConfig{
			MCP: []PiMCPServer{{Name: "filesystem", Enabled: true}}, MCPRead: ConfigOK,
			Tools: []PiTool{{Name: "bash", Enabled: true}, {Name: "grep", Enabled: false}}, ToolsRead: ConfigOK,
		},
		Attention: attentionOf(clis),
	}, nil
}

type fixture struct {
	remote   string // client address; defaults to a documentation address
	mux      *http.ServeMux
	src      *fakeSource
	fallback *int
}

// newFixture mounts the admin page next to a stand-in for the Pi Web proxy at
// "/", so a request that falls through to Pi Web is visible.
func newFixture(t *testing.T, password string) *fixture {
	t.Helper()
	src := &fakeSource{version: "1.5.0"}
	mux := http.NewServeMux()
	hits := 0
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("X-Pi-Web", "1")
		_, _ = w.Write([]byte("pi web"))
	})
	Mount(mux, Options{Password: password, PiWebEnabled: true, Source: src})
	return &fixture{mux: mux, src: src, fallback: &hits}
}

func (f *fixture) do(method, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, body)
	req.RemoteAddr = "203.0.113.7:5555"
	if f.remote != "" {
		req.RemoteAddr = f.remote
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) login(t *testing.T) *http.Cookie {
	t.Helper()
	rec := f.do(http.MethodPost, "/admin/login", url.Values{"password": {adminPassword}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d, body %s", rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	t.Fatal("login set no session cookie")
	return nil
}

// Without ADMIN_PASSWORD the page and every status route are closed, and no
// request falls through to the Pi Web proxy.
func TestDisabledWithoutPassword(t *testing.T) {
	for _, password := range []string{"", "   "} {
		f := newFixture(t, password)
		for _, tc := range []struct{ method, path string }{
			{"GET", "/admin"}, {"GET", "/admin/"}, {"GET", "/admin/api/status"},
			{"POST", "/admin/refresh"}, {"POST", "/admin/login"}, {"POST", "/admin/logout"},
			{"GET", "/admin/assets/admin.css"}, {"GET", "/admin/anything/else"},
		} {
			rec := f.do(tc.method, tc.path, url.Values{"password": {""}})
			if rec.Code != http.StatusNotFound {
				t.Errorf("%q: %s %s = %d, want 404", password, tc.method, tc.path, rec.Code)
			}
			if rec.Header().Get("X-Pi-Web") != "" {
				t.Errorf("%s %s reached the Pi Web proxy", tc.method, tc.path)
			}
		}
		if *f.fallback != 0 {
			t.Errorf("proxy received %d admin requests", *f.fallback)
		}
		if f.src.calls != 0 {
			t.Errorf("status was collected while disabled (%d calls)", f.src.calls)
		}
		// The rest of the site is untouched.
		if rec := f.do("GET", "/", nil); rec.Header().Get("X-Pi-Web") == "" {
			t.Error("root no longer reaches Pi Web")
		}
	}
}

func TestMountRequiresSource(t *testing.T) {
	mux := http.NewServeMux()
	Mount(mux, Options{Password: adminPassword})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("no source: %d, want 404", rec.Code)
	}
}

func TestUnauthenticatedCannotReadStatus(t *testing.T) {
	f := newFixture(t, adminPassword)

	rec := f.do("GET", "/admin/", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "管理密码") {
		t.Fatalf("expected the login page, got %d", rec.Code)
	}
	for _, leak := range []string{"v2026.12.02-a4f1", "ReadFile", "filesystem", "CLI 清单"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("login page leaks %q", leak)
		}
	}
	if rec := f.do("GET", "/admin/api/status", nil); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "v2026") {
		t.Errorf("api/status = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do("POST", "/admin/refresh", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("refresh = %d", rec.Code)
	}
	if f.src.calls != 0 {
		t.Errorf("an unauthenticated request caused %d status checks", f.src.calls)
	}

	// Cookies that are not admin sessions do not count.
	for _, c := range []*http.Cookie{
		{Name: cookieName, Value: "forged"},
		{Name: cookieName, Value: ""},
		{Name: "pi_session", Value: piWebPassword},
	} {
		if rec := f.do("GET", "/admin/api/status", nil, c); rec.Code != http.StatusUnauthorized {
			t.Errorf("cookie %v: %d", c, rec.Code)
		}
	}
}

func TestLoginPasswords(t *testing.T) {
	f := newFixture(t, adminPassword)

	// Wrong passwords, including the Pi Web password and the MCP token, fail.
	// They come from another address so they do not lock out the later login.
	f.remote = "198.51.100.9:4000"
	for _, wrong := range []string{"", "wrong", adminPassword + " ", piWebPassword, boxToken} {
		rec := f.do("POST", "/admin/login", url.Values{"password": {wrong}})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("password %q: status %d, want 401", wrong, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "密码不正确，请重试。") {
			t.Errorf("password %q: no error message", wrong)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == cookieName {
				t.Errorf("password %q: a session was issued", wrong)
			}
		}
	}

	f.remote = ""

	// Basic auth (Pi Web) and bearer tokens (MCP) do not open the admin page.
	req := httptest.NewRequest("GET", "/admin/api/status", nil)
	req.SetBasicAuth("pi", piWebPassword)
	req.Header.Set("Authorization", "Bearer "+boxToken)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("other credentials opened the admin API: %d", rec.Code)
	}

	// The right password works and issues a hardened cookie.
	cookie := f.login(t)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/admin" || cookie.Secure {
		t.Errorf("cookie = %+v", cookie)
	}
	if rec := f.do("GET", "/admin/", nil, cookie); !strings.Contains(rec.Body.String(), "CLI 清单") {
		t.Errorf("dashboard not shown after login: %s", rec.Body)
	}
}

func TestSecureCookieBehindTLS(t *testing.T) {
	f := newFixture(t, adminPassword)
	req := httptest.NewRequest("POST", "/admin/login", strings.NewReader("password="+url.QueryEscape(adminPassword)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	var secure bool
	for _, c := range rec.Result().Cookies() {
		secure = secure || (c.Name == cookieName && c.Secure)
	}
	if !secure {
		t.Error("session cookie is not Secure behind HTTPS")
	}
}

func TestAdminRedirectsToCanonicalPath(t *testing.T) {
	f := newFixture(t, adminPassword)
	rec := f.do("GET", "/admin", nil)
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/admin/" {
		t.Errorf("/admin = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAPIStatusAndLogout(t *testing.T) {
	f := newFixture(t, adminPassword)
	cookie := f.login(t)

	rec := f.do("GET", "/admin/api/status", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") ||
		!strings.Contains(rec.Body.String(), `"build":"v2026.12.02-a4f1"`) {
		t.Fatalf("api/status = %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	// Logout revokes the server-side session, not just the cookie.
	if rec := f.do("POST", "/admin/logout", nil, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("logout = %d", rec.Code)
	}
	if rec := f.do("GET", "/admin/api/status", nil, cookie); rec.Code != http.StatusUnauthorized {
		t.Errorf("revoked session still works: %d", rec.Code)
	}
}

func TestMethodsAndUnknownPaths(t *testing.T) {
	f := newFixture(t, adminPassword)
	cookie := f.login(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"POST", "/admin/", http.StatusMethodNotAllowed},
		{"GET", "/admin/login", http.StatusMethodNotAllowed},
		{"GET", "/admin/refresh", http.StatusMethodNotAllowed},
		{"POST", "/admin/api/status", http.StatusMethodNotAllowed},
		{"GET", "/admin/nope", http.StatusNotFound},
		{"GET", "/admin/assets/secret.txt", http.StatusNotFound},
	} {
		if rec := f.do(tc.method, tc.path, nil, cookie); rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}
	// Path traversal never serves anything: the mux cleans the path away from /admin/.
	if rec := f.do("GET", "/admin/assets/../../etc/passwd", nil, cookie); rec.Code == http.StatusOK {
		t.Errorf("traversal served content: %s", rec.Body)
	}
	// Static assets are served with the right types.
	if rec := f.do("GET", "/admin/assets/admin.css", nil); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") {
		t.Errorf("css = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := f.do("GET", "/admin/assets/admin.js", nil); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("js = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestSecurityHeaders(t *testing.T) {
	f := newFixture(t, adminPassword)
	rec := f.do("GET", "/admin/", nil)
	h := rec.Header()
	for k, want := range map[string]string{
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
	csp := h.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "http") {
		t.Errorf("CSP = %q", csp)
	}
	// The page makes no external requests.
	for _, ref := range []string{"http://", "https://", "//cdn", "googleapis"} {
		if strings.Contains(rec.Body.String(), ref) {
			t.Errorf("login page references %q", ref)
		}
	}
}

func TestCrossOriginPostsAreRejected(t *testing.T) {
	f := newFixture(t, adminPassword)
	cookie := f.login(t)
	post := func(path, origin string, c *http.Cookie, form url.Values) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
		req.Host = "box.example.com"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	good := url.Values{"password": {adminPassword}}
	if got := post("/admin/login", "https://evil.example", nil, good); got != http.StatusForbidden {
		t.Errorf("cross-origin login = %d", got)
	}
	if got := post("/admin/login", "null", nil, good); got != http.StatusForbidden {
		t.Errorf("null-origin login = %d", got)
	}
	if got := post("/admin/refresh", "https://evil.example", cookie, nil); got != http.StatusForbidden {
		t.Errorf("cross-origin refresh = %d", got)
	}
	if got := post("/admin/logout", "https://evil.example", cookie, nil); got != http.StatusForbidden {
		t.Errorf("cross-origin logout = %d", got)
	}
	if got := post("/admin/refresh", "https://box.example.com", cookie, nil); got != http.StatusOK {
		t.Errorf("same-origin refresh = %d", got)
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	f := newFixture(t, adminPassword)
	for i := 0; i < maxFailures; i++ {
		f.do("POST", "/admin/login", url.Values{"password": {"nope"}})
	}
	// Even the right password is refused while locked out.
	rec := f.do("POST", "/admin/login", url.Values{"password": {adminPassword}})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("locked-out login = %d", rec.Code)
	}
}

func TestLimiterRecovers(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	l := newLimiter(func() time.Time { return now })
	for i := 0; i < maxFailures; i++ {
		if !l.reserve("a") {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
	}
	if l.reserve("a") {
		t.Fatal("should be locked")
	}
	if !l.reserve("b") {
		t.Fatal("other clients are unaffected")
	}
	now = now.Add(lockDuration + time.Second)
	if !l.reserve("a") {
		t.Fatal("lock should expire")
	}
	// A successful login clears the count.
	l.success("a")
	for i := 0; i < maxFailures; i++ {
		if !l.reserve("a") {
			t.Fatalf("after success, attempt %d should be allowed", i+1)
		}
	}
}

// Concurrent guesses cannot exceed the limit: the slot is taken before the
// password is checked.
func TestLimiterBoundsConcurrentAttempts(t *testing.T) {
	l := newLimiter(time.Now)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if l.reserve("attacker") {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := allowed.Load(); got != maxFailures {
		t.Errorf("%d of 200 concurrent attempts were allowed, want %d", got, maxFailures)
	}
}

func TestConcurrentWrongPasswordsAreBounded(t *testing.T) {
	f := newFixture(t, adminPassword)
	var unauthorized, limited atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			switch f.do("POST", "/admin/login", url.Values{"password": {"guess"}}).Code {
			case http.StatusUnauthorized:
				unauthorized.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if unauthorized.Load() != maxFailures || limited.Load() != 100-maxFailures {
		t.Errorf("401s=%d 429s=%d, want %d and %d", unauthorized.Load(), limited.Load(), maxFailures, 100-maxFailures)
	}
}

func TestSessionExpiry(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := newSessions(func() time.Time { return now })
	tok := s.create()
	if !s.valid(tok) {
		t.Fatal("fresh session invalid")
	}
	now = now.Add(sessionTTL + time.Second)
	if s.valid(tok) {
		t.Fatal("expired session still valid")
	}
}

// ---- dashboard rendering and refresh behavior ----

func TestDashboardRendersAllSections(t *testing.T) {
	f := newFixture(t, adminPassword)
	body := f.do("GET", "/admin/", nil, f.login(t)).Body.String()
	for _, want := range []string{
		"工作机状态", "构建版本", "v2026.12.02-a4f1", "Pi Web 版本", "未知", "上次检查时间",
		"返回 Pi Web", "刷新状态", "值得关注", "未安装", "认证未配置", "无法判断",
		"CLI 清单", "Agent CLI", "服务 CLI", "已配置 · 未验证", "未配置",
		"本机服务", "入口要求认证", "未发现入口", "其他 Agent → 这台 Box", "ReadFile", "WriteFile", "ExecCommand", "exec_task",
		"Pi 工具配置", "Pi → 外部 MCP 服务", "filesystem", "内置工具", "启用", "禁用",
		"仅显示配置；未验证当前会话是否加载。", "认证状态基于本机检查，不验证远端。", "仅检查本机入口，不调用模型或工具。",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}
	// Not installed shows 未安装 with an em dash for auth; no upgrade/login controls.
	if !strings.Contains(body, "—") {
		t.Error("missing em dash for uninstalled CLI")
	}
	for _, forbidden := range []string{"升级", "登录 ", "启动", "停止", "测试"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("read-only page offers %q", forbidden)
		}
	}
	// Order of sections follows the mobile order: services, CLI, Pi.
	if i, j, k := strings.Index(body, "本机服务"), strings.Index(body, "CLI 清单"), strings.Index(body, "Pi 工具配置"); !(i < j && j < k) {
		t.Errorf("section order = %d %d %d", i, j, k)
	}
	// No polling.
	js := f.do("GET", "/admin/assets/admin.js", nil).Body.String()
	if strings.Contains(js, "setInterval") || strings.Contains(js, "setTimeout") {
		t.Error("admin.js polls")
	}
}

func TestRefreshReturnsFreshFragment(t *testing.T) {
	f := newFixture(t, adminPassword)
	cookie := f.login(t)
	f.src.version = "9.9.9"
	rec := f.do("POST", "/admin/refresh", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "v9.9.9") {
		t.Fatalf("refresh = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "<html") {
		t.Error("refresh must return a fragment, not a page")
	}
}

// A failed refresh keeps the previous result and says so.
func TestRefreshFailureKeepsLastResult(t *testing.T) {
	f := newFixture(t, adminPassword)
	cookie := f.login(t)
	if body := f.do("GET", "/admin/", nil, cookie).Body.String(); !strings.Contains(body, "v1.5.0") {
		t.Fatal("first load should succeed")
	}

	f.src.failNext = true
	if rec := f.do("POST", "/admin/refresh", nil, cookie); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("failed refresh = %d, want 503", rec.Code)
	}
	body := f.do("GET", "/admin/", nil, cookie).Body.String()
	if !strings.Contains(body, "刷新失败，正在显示上次检查结果") || !strings.Contains(body, "v1.5.0") {
		t.Errorf("page after a failed refresh should keep the last result and flag it:\n%s", body)
	}

	// Recovery clears the notice.
	f.src.failNext = false
	f.src.version = "2.0.0"
	body = f.do("GET", "/admin/", nil, cookie).Body.String()
	if strings.Contains(body, "刷新失败") || !strings.Contains(body, "v2.0.0") {
		t.Errorf("recovered page = %s", body)
	}
}

func TestFirstCheckFailureShowsEmptyState(t *testing.T) {
	f := newFixture(t, adminPassword)
	cookie := f.login(t)
	f.src.failNext = true
	rec := f.do("GET", "/admin/", nil, cookie)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "刷新失败，暂无可显示的检查结果") || !strings.Contains(body, "尚无检查结果") {
		t.Errorf("empty failure state = %d %s", rec.Code, body)
	}
	if rec := f.do("GET", "/admin/api/status", nil, cookie); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("api/status with no data = %d, want 503", rec.Code)
	}
}

func TestEmptyPiConfigurationStates(t *testing.T) {
	src := sourceFunc(func(context.Context) (*Snapshot, error) {
		return &Snapshot{
			CheckedAt: time.Now(), Build: "x", PiWebVersion: Unknown,
			Pi: PiConfig{MCP: []PiMCPServer{}, MCPRead: ConfigMissing, Tools: []PiTool{}, ToolsRead: ConfigUnreadable},
		}, nil
	})
	mux := http.NewServeMux()
	Mount(mux, Options{Password: adminPassword, Source: src})
	f := &fixture{mux: mux, src: &fakeSource{}, fallback: new(int)}
	body := f.do("GET", "/admin/", nil, f.login(t)).Body.String()
	for _, want := range []string{"未配置 MCP 服务。", "无法读取 Pi 的工具配置。", "暂无需要关注的项"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	// Pi Web disabled: no link back to a proxy that does not exist.
	if strings.Contains(body, `href="/"`) {
		t.Error("link to Pi Web shown while Pi Web is disabled")
	}
}

type sourceFunc func(context.Context) (*Snapshot, error)

func (f sourceFunc) Collect(ctx context.Context) (*Snapshot, error) { return f(ctx) }

// Names from configuration are HTML-escaped.
func TestOutputIsEscaped(t *testing.T) {
	src := sourceFunc(func(context.Context) (*Snapshot, error) {
		return &Snapshot{
			CheckedAt: time.Now(), Build: "<script>alert(1)</script>", PiWebVersion: Unknown,
			Pi: PiConfig{MCP: []PiMCPServer{{Name: "<img src=x onerror=alert(1)>", Enabled: true}}, MCPRead: ConfigOK, ToolsRead: ConfigOK},
		}, nil
	})
	mux := http.NewServeMux()
	Mount(mux, Options{Password: adminPassword, Source: src})
	f := &fixture{mux: mux, src: &fakeSource{}, fallback: new(int)}
	body := f.do("GET", "/admin/", nil, f.login(t)).Body.String()
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "<img src=x") {
		t.Errorf("unescaped content in page: %s", body)
	}
}

// Concurrent refreshes share one check instead of stacking probes.
func TestConcurrentRefreshesAreCoalesced(t *testing.T) {
	gate := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	src := sourceFunc(func(context.Context) (*Snapshot, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-gate
		return &Snapshot{CheckedAt: time.Now(), Build: "x", PiWebVersion: Unknown, Pi: PiConfig{MCPRead: ConfigOK, ToolsRead: ConfigOK}}, nil
	})
	mux := http.NewServeMux()
	Mount(mux, Options{Password: adminPassword, Source: src})
	f := &fixture{mux: mux, src: &fakeSource{}, fallback: new(int)}
	cookie := f.login(t)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.do("POST", "/admin/refresh", nil, cookie)
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(gate)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("collected %d times for 4 simultaneous refreshes, want 1", calls)
	}
}

// A check that hangs holds no lock: other requests still get the last result,
// and a request waiting on the hung check gives up when it is cancelled.
func TestHungCheckDoesNotBlockOtherRequests(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	gate := make(chan struct{})
	started := make(chan struct{}, 4)
	src := sourceFunc(func(context.Context) (*Snapshot, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n > 1 {
			started <- struct{}{}
			<-gate
		}
		return &Snapshot{CheckedAt: time.Now(), Build: "build-" + strconv.Itoa(n), PiWebVersion: Unknown, Pi: PiConfig{MCPRead: ConfigOK, ToolsRead: ConfigOK}}, nil
	})
	mux := http.NewServeMux()
	Mount(mux, Options{Password: adminPassword, Source: src})
	f := &fixture{mux: mux, src: &fakeSource{}, fallback: new(int)}
	cookie := f.login(t)

	// First load succeeds and is remembered.
	if body := f.do("GET", "/admin/", nil, cookie).Body.String(); !strings.Contains(body, "build-1") {
		t.Fatal("first load failed")
	}

	// A refresh starts and hangs.
	ctx, cancel := context.WithCancel(context.Background())
	refreshDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest("POST", "/admin/refresh", nil).WithContext(ctx)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		refreshDone <- rec.Code
	}()
	<-started

	// Other requests are not stuck behind it and see the previous result.
	apiDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { apiDone <- f.do("GET", "/admin/api/status", nil, cookie) }()
	select {
	case rec := <-apiDone:
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "build-1") {
			t.Errorf("api/status during a hung check = %d %s", rec.Code, rec.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("api/status blocked behind a hung check")
	}

	// Cancelling the waiting request releases it.
	cancel()
	select {
	case code := <-refreshDone:
		if code != http.StatusServiceUnavailable {
			t.Errorf("cancelled refresh = %d, want 503", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a cancelled request kept waiting for the check")
	}

	// A page load waits for the same in-flight check, not a second one, and
	// shows the previous result with a notice if it is cancelled too.
	pageCtx, pageCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer pageCancel()
	req := httptest.NewRequest("GET", "/admin/", nil).WithContext(pageCtx)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "build-1") || !strings.Contains(body, "刷新失败，正在显示上次检查结果") {
		t.Errorf("page during a hung check:\n%s", body)
	}
	mu.Lock()
	if calls != 2 {
		t.Errorf("source called %d times, want 2 (waiters join the running check)", calls)
	}
	mu.Unlock()

	// When the check finally finishes, the next load shows it.
	close(gate)
	deadline := time.Now().Add(3 * time.Second)
	for {
		body := f.do("GET", "/admin/", nil, cookie).Body.String()
		if strings.Contains(body, "build-2") && !strings.Contains(body, "刷新失败") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recovered page never showed the new result:\n%s", body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
