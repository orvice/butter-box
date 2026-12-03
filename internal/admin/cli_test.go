package admin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	tests := map[string]string{
		"1.5.0\n":                            "v1.5.0",
		"codex-cli 0.165.0":                  "v0.165.0",
		"gh version 2.104.0 (2026-11-12)":    "v2.104.0",
		"2026.12.02-8b70b6c":                 "v2026.12.02-8b70b6c",
		"glab 1.2.3":                         "v1.2.3",
		"OpenCode 0.2.9 (build abc)":         "v0.2.9",
		"":                                   "",
		"no digits here":                     "",
		"usage: tool [flags]\nerror: failed": "",
	}
	for in, want := range tests {
		if got := parseVersion(in); got != want {
			t.Errorf("parseVersion(%q) = %q, want %q", in, got, want)
		}
	}
	// A token that is too long to be a version is dropped, not truncated.
	if got := parseVersion("1.0.0-" + strings.Repeat("a", 60)); got != "" {
		t.Errorf("long token = %q, want empty", got)
	}
}

func TestAuthChecks(t *testing.T) {
	// Fixtures follow the real file shapes with made-up values.
	const (
		piAuth      = `{"openrouter":{"type":"api_key","key":"` + secretMarker + `"}}`
		codexAuth   = `{"OPENAI_API_KEY":null,"tokens":{"id_token":"` + secretMarker + `","access_token":"` + secretMarker + `"},"last_refresh":"2026-12-01T00:00:00Z"}`
		cursorAuth  = `{"accessToken":"` + secretMarker + `","refreshToken":"` + secretMarker + `"}`
		openCodeAut = `{"anthropic":{"type":"api","key":"` + secretMarker + `"}}`
		prettyEmpty = "{\n}\n"
	)
	tests := []struct {
		name  string
		auth  func(*authEnv) AuthState
		files map[string]string // relative to HOME
		env   map[string]string
		want  AuthState
	}{
		// Pi: configured on positive evidence only; otherwise unknown.
		{"pi auth.json", authPi, map[string]string{".pi/agent/auth.json": piAuth}, nil, AuthConfiguredUnverified},
		{"pi auth.json, pretty-printed", authPi, map[string]string{".pi/agent/auth.json": "{\n  \"openrouter\": {\n    \"type\": \"api_key\",\n    \"key\": \"k\"\n  }\n}\n"}, nil, AuthConfiguredUnverified},
		{"pi empty auth.json is not evidence", authPi, map[string]string{".pi/agent/auth.json": "{}"}, nil, AuthUnknown},
		{"pi pretty-printed empty auth.json is not evidence", authPi, map[string]string{".pi/agent/auth.json": prettyEmpty}, nil, AuthUnknown},
		{"pi entry with no credential is not evidence", authPi, map[string]string{".pi/agent/auth.json": `{"openrouter":{}}`}, nil, AuthUnknown},
		{"pi malformed auth.json", authPi, map[string]string{".pi/agent/auth.json": "{not json"}, nil, AuthUnknown},
		{"pi models.json inline apiKey", authPi, map[string]string{".pi/agent/models.json": `{"providers":{"any":{"api":"openai-completions","apiKey":"k","baseUrl":"http://x","models":[]}}}`}, nil, AuthConfiguredUnverified},
		{"pi models.json without keys", authPi, map[string]string{".pi/agent/models.json": `{"providers":{"x":{"modelOverrides":{}}}}`}, nil, AuthUnknown},
		{"pi nothing is not 'not configured'", authPi, nil, nil, AuthUnknown},
		{"pi ANTHROPIC_API_KEY", authPi, nil, map[string]string{"ANTHROPIC_API_KEY": "x"}, AuthConfiguredUnverified},
		{"pi ANTHROPIC_AUTH_TOKEN", authPi, nil, map[string]string{"ANTHROPIC_AUTH_TOKEN": "x"}, AuthConfiguredUnverified},
		{"pi ANTHROPIC_OAUTH_TOKEN", authPi, nil, map[string]string{"ANTHROPIC_OAUTH_TOKEN": "x"}, AuthConfiguredUnverified},
		{"pi COPILOT_GITHUB_TOKEN", authPi, nil, map[string]string{"COPILOT_GITHUB_TOKEN": "x"}, AuthConfiguredUnverified},
		{"pi blank variable is not evidence", authPi, nil, map[string]string{"ANTHROPIC_API_KEY": "  "}, AuthUnknown},
		{"pi custom agent dir", authPi, map[string]string{"alt/auth.json": piAuth}, map[string]string{"PI_CODING_AGENT_DIR": "@HOME/alt"}, AuthConfiguredUnverified},
		// Codex
		{"codex tokens", authCodex, map[string]string{".codex/auth.json": codexAuth}, nil, AuthConfiguredUnverified},
		{"codex api key in auth.json", authCodex, map[string]string{".codex/auth.json": `{"OPENAI_API_KEY":"` + secretMarker + `"}`}, nil, AuthConfiguredUnverified},
		{"codex api key env", authCodex, nil, map[string]string{"OPENAI_API_KEY": "x"}, AuthConfiguredUnverified},
		{"codex config only", authCodex, map[string]string{".codex/config.toml": "x=1"}, nil, AuthUnknown},
		{"codex nothing", authCodex, nil, nil, AuthNotConfigured},
		{"codex null key and no tokens", authCodex, map[string]string{".codex/auth.json": `{"OPENAI_API_KEY":null}`}, nil, AuthNotConfigured},
		{"codex pretty-printed empty", authCodex, map[string]string{".codex/auth.json": prettyEmpty}, nil, AuthNotConfigured},
		{"codex metadata only", authCodex, map[string]string{".codex/auth.json": `{"last_refresh":"2026-12-01T00:00:00Z"}`}, nil, AuthUnknown},
		// Cursor CLI
		{"cursor auth.json", authCursor, map[string]string{".config/cursor/auth.json": cursorAuth}, nil, AuthConfiguredUnverified},
		{"cursor api key", authCursor, nil, map[string]string{"CURSOR_API_KEY": "x"}, AuthConfiguredUnverified},
		{"cursor nothing", authCursor, nil, nil, AuthNotConfigured},
		{"cursor empty auth.json", authCursor, map[string]string{".config/cursor/auth.json": "{}"}, nil, AuthNotConfigured},
		{"cursor pretty-printed empty auth.json", authCursor, map[string]string{".config/cursor/auth.json": prettyEmpty}, nil, AuthNotConfigured},
		{"cursor blank tokens", authCursor, map[string]string{".config/cursor/auth.json": `{"accessToken":"","refreshToken":""}`}, nil, AuthNotConfigured},
		{"cursor unrecognized structure", authCursor, map[string]string{".config/cursor/auth.json": `{"session":"opaque"}`}, nil, AuthUnknown},
		{"cursor malformed", authCursor, map[string]string{".config/cursor/auth.json": "<<<"}, nil, AuthUnknown},
		{"cursor xdg", authCursor, map[string]string{"xdg/cursor/auth.json": cursorAuth}, map[string]string{"XDG_CONFIG_HOME": "@HOME/xdg"}, AuthConfiguredUnverified},
		{"cursor auth.json is a directory", authCursor, map[string]string{".config/cursor/auth.json/x": "x"}, nil, AuthUnknown},
		// OpenCode: positive evidence only.
		{"opencode auth.json", authOpenCode, map[string]string{".local/share/opencode/auth.json": openCodeAut}, nil, AuthConfiguredUnverified},
		{"opencode provider env", authOpenCode, nil, map[string]string{"OPENROUTER_API_KEY": "x"}, AuthConfiguredUnverified},
		{"opencode empty auth.json", authOpenCode, map[string]string{".local/share/opencode/auth.json": "{}"}, nil, AuthUnknown},
		{"opencode config only", authOpenCode, map[string]string{".config/opencode/opencode.json": "{}"}, nil, AuthUnknown},
		{"opencode nothing", authOpenCode, nil, nil, AuthUnknown},
		// gh
		{"gh hosts.yml", authGH, map[string]string{".config/gh/hosts.yml": "github.com:\n    user: u\n"}, nil, AuthConfiguredUnverified},
		{"gh token env", authGH, nil, map[string]string{"GH_TOKEN": "x"}, AuthConfiguredUnverified},
		{"gh no hosts", authGH, map[string]string{".config/gh/hosts.yml": "# empty\n"}, nil, AuthNotConfigured},
		{"gh nothing", authGH, nil, nil, AuthNotConfigured},
		// glab
		{"glab token in config", authGlab, map[string]string{".config/glab-cli/config.yml": "hosts:\n  gitlab.com:\n    token: glpat-x\n"}, nil, AuthConfiguredUnverified},
		{"glab keyring config", authGlab, map[string]string{".config/glab-cli/config.yml": "hosts:\n  gitlab.com:\n    token: !!null\n"}, nil, AuthUnknown},
		{"glab token env", authGlab, nil, map[string]string{"GITLAB_TOKEN": "x"}, AuthConfiguredUnverified},
		{"glab nothing", authGlab, nil, nil, AuthNotConfigured},
		// gog is never claimed.
		{"gog with config", authGog, map[string]string{".config/gogcli/config.json": "{}"}, nil, AuthUnknown},
		{"gog with nothing", authGog, nil, nil, AuthUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			for rel, content := range tc.files {
				writeFile(t, home+"/"+rel, content)
			}
			env := map[string]string{"HOME": home}
			for k, v := range tc.env {
				env[k] = strings.ReplaceAll(v, "@HOME", home)
			}
			if got := tc.auth(newAuthEnv(envOf(env))); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A FIFO or other non-regular file is refused without opening it, so a
// configuration path that points at one cannot stall a check.
func TestReadRegularRefusesNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	fifo := dir + "/fifo"
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := readRegular(fifo, 1024); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was read")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reading a FIFO blocked")
	}

	if _, err := readRegular(dir, 1024); err == nil {
		t.Error("a directory was read")
	}
	if _, err := readRegular(dir+"/missing", 1024); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file error = %v, want ErrNotExist", err)
	}
	writeFile(t, dir+"/big", strings.Repeat("x", 2048))
	if _, err := readRegular(dir+"/big", 1024); err == nil {
		t.Error("an oversized file was read")
	}
	writeFile(t, dir+"/ok", "hello")
	if data, err := readRegular(dir+"/ok", 1024); err != nil || string(data) != "hello" {
		t.Errorf("ok file = %q, %v", data, err)
	}

	// The same guards cover the Pi configuration and the pi-web package file.
	writeFile(t, dir+"/.pi/agent/settings.json", `{"defaultTools":["read"]}`)
	if err := syscall.Mkfifo(dir+"/.pi/agent/mcp.json", 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	cfgDone := make(chan PiConfig, 1)
	go func() { cfgDone <- readPiConfig(envOf(nil), dir) }()
	select {
	case cfg := <-cfgDone:
		if cfg.MCPRead != ConfigUnreadable {
			t.Errorf("FIFO mcp.json = %q, want unreadable", cfg.MCPRead)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("readPiConfig blocked on a FIFO")
	}
}

func TestExecRunnerEnvironmentAndTimeout(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", secretMarker)
	t.Setenv("CURSOR_API_KEY", secretMarker)
	t.Setenv("ADMIN_PASSWORD", secretMarker)

	out, err := execRunner{}.Run(context.Background(), "/usr/bin/env", nil)
	if err != nil {
		t.Skipf("/usr/bin/env unavailable: %v", err)
	}
	if strings.Contains(out, secretMarker) {
		t.Error("credentials were passed to a probe")
	}
	if !strings.Contains(out, "PATH=") || !strings.Contains(out, "PI_OFFLINE=1") {
		t.Errorf("probe environment missing PATH or offline switches:\n%s", out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (execRunner{}).Run(ctx, "/bin/sleep", []string{"30"}); err == nil {
		t.Fatal("expected a timeout error")
	}
	if time.Since(start) > 5*time.Second {
		t.Error("timed-out probe was not killed promptly")
	}

	// Failure text is generic: nothing from the command leaks into the error.
	if _, err := (execRunner{}).Run(context.Background(), "/bin/sh", []string{"-c", "echo " + secretMarker + " >&2; exit 3"}); err == nil || strings.Contains(err.Error(), secretMarker) {
		t.Errorf("error = %v", err)
	}
}

// The Pi Web check is one bare GET to loopback: no credentials, no redirects.
func TestLoopbackProber(t *testing.T) {
	var gotAuth, gotCookie atomic.Value
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		gotCookie.Store(r.Header.Get("Cookie"))
		if r.URL.Path != "/" {
			t.Errorf("redirect was followed to %s", r.URL.Path)
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	})
	redirecting := httptest.NewServer(mux)
	defer redirecting.Close()

	probe := func(srv *httptest.Server) (ProbeResult, error) {
		_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
		p, _ := strconv.Atoi(port)
		return loopbackProber{}.Probe(context.Background(), p)
	}

	res, err := probe(redirecting)
	if err != nil || res.Status != http.StatusFound || res.Location != "/login" || res.LoginForm {
		t.Fatalf("redirect probe = %+v, %v", res, err)
	}
	if hits.Load() != 1 {
		t.Errorf("hits = %d, want 1 (redirect must not be followed)", hits.Load())
	}
	if a, c := gotAuth.Load(), gotCookie.Load(); a != "" || c != "" {
		t.Errorf("probe sent credentials: auth=%q cookie=%q", a, c)
	}

	serve := func(ctype, body string, status int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", ctype)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	}
	for _, tc := range []struct {
		name, ctype, body string
		status            int
		want              bool
	}{
		{"html with a password field", "text/html; charset=utf-8", `<form><input type="password" name="p"></form>`, 200, true},
		{"single quotes, any case", "text/html", `<INPUT class=x TYPE='Password'>`, 200, true},
		{"html without one", "text/html", `<h1>workbench</h1><input type="text">`, 200, false},
		{"json is not inspected", "application/json", `{"html":"<input type=password>"}`, 200, false},
		{"401 page", "text/html", `<input type="password">`, 401, false},
	} {
		srv := serve(tc.ctype, tc.body, tc.status)
		res, err := probe(srv)
		srv.Close()
		if err != nil || res.LoginForm != tc.want || res.Status != tc.status {
			t.Errorf("%s: %+v, %v; want LoginForm=%v", tc.name, res, err, tc.want)
		}
	}

	// Nothing listening: an error, which maps to "unknown".
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if _, err := (loopbackProber{}).Probe(context.Background(), closedPort); err == nil {
		t.Error("expected an error for a closed port")
	}
}
