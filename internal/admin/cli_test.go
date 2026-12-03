package admin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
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
	const secret = "{\"k\":\"" + secretMarker + "\"}"
	tests := []struct {
		name  string
		auth  func(*authEnv) AuthState
		files map[string]string // relative to HOME
		env   map[string]string
		want  AuthState
	}{
		// Pi
		{"pi auth.json", authPi, map[string]string{".pi/agent/auth.json": secret}, nil, AuthConfiguredUnverified},
		{"pi empty auth.json and nothing else", authPi, map[string]string{".pi/agent/auth.json": "{}"}, nil, AuthNotConfigured},
		{"pi provider env", authPi, nil, map[string]string{"ANTHROPIC_API_KEY": "x"}, AuthConfiguredUnverified},
		{"pi nothing", authPi, nil, nil, AuthNotConfigured},
		{"pi custom providers only", authPi, map[string]string{".pi/agent/models.json": "{\"providers\":{}}"}, nil, AuthUnknown},
		{"pi custom agent dir", authPi, map[string]string{"alt/auth.json": secret}, map[string]string{"PI_CODING_AGENT_DIR": "@HOME/alt"}, AuthConfiguredUnverified},
		// Codex
		{"codex auth.json", authCodex, map[string]string{".codex/auth.json": secret}, nil, AuthConfiguredUnverified},
		{"codex api key", authCodex, nil, map[string]string{"OPENAI_API_KEY": "x"}, AuthConfiguredUnverified},
		{"codex config only", authCodex, map[string]string{".codex/config.toml": "x=1"}, nil, AuthUnknown},
		{"codex nothing", authCodex, nil, nil, AuthNotConfigured},
		// Cursor CLI
		{"cursor auth.json", authCursor, map[string]string{".config/cursor/auth.json": secret}, nil, AuthConfiguredUnverified},
		{"cursor api key", authCursor, nil, map[string]string{"CURSOR_API_KEY": "x"}, AuthConfiguredUnverified},
		{"cursor nothing", authCursor, nil, nil, AuthNotConfigured},
		{"cursor xdg", authCursor, map[string]string{"xdg/cursor/auth.json": secret}, map[string]string{"XDG_CONFIG_HOME": "@HOME/xdg"}, AuthConfiguredUnverified},
		// OpenCode
		{"opencode auth.json", authOpenCode, map[string]string{".local/share/opencode/auth.json": secret}, nil, AuthConfiguredUnverified},
		{"opencode provider env", authOpenCode, nil, map[string]string{"OPENROUTER_API_KEY": "x"}, AuthConfiguredUnverified},
		{"opencode config only", authOpenCode, map[string]string{".config/opencode/opencode.json": "{}"}, nil, AuthUnknown},
		{"opencode nothing", authOpenCode, nil, nil, AuthNotConfigured},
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

// An unreadable config never becomes "not configured".
func TestAuthUnreadableIsUnknown(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}
	home := t.TempDir()
	writeFile(t, home+"/.config/gh/hosts.yml", "github.com:\n")
	if err := os.Chmod(home+"/.config/gh/hosts.yml", 0); err != nil {
		t.Fatal(err)
	}
	if got := authGH(newAuthEnv(envOf(map[string]string{"HOME": home}))); got != AuthUnknown {
		t.Errorf("unreadable hosts.yml = %q, want unknown", got)
	}
	// Unknown home directory: nothing can be judged.
	if got := authCursor(&authEnv{getenv: envOf(nil)}); got != AuthUnknown {
		t.Errorf("no home = %q, want unknown", got)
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
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		gotCookie.Store(r.Header.Get("Cookie"))
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		t.Errorf("redirect was followed to %s", r.URL.Path)
	}))
	defer target.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))
	var p int
	for _, c := range port {
		p = p*10 + int(c-'0')
	}

	code, err := loopbackProber{}.Probe(context.Background(), p)
	if err != nil || code != http.StatusFound {
		t.Fatalf("Probe = %d, %v; want 302", code, err)
	}
	if hits.Load() != 1 {
		t.Errorf("hits = %d, want 1", hits.Load())
	}
	if a, c := gotAuth.Load(), gotCookie.Load(); a != "" || c != "" {
		t.Errorf("probe sent credentials: auth=%q cookie=%q", a, c)
	}

	// Nothing listening: an error, which maps to "unknown".
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if _, err := (loopbackProber{}).Probe(context.Background(), closedPort); err == nil {
		t.Error("expected an error for a closed port")
	}
}
