package admin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const secretMarker = "sk-SECRET-do-not-leak"

func baseCollector(home string, r *fakeRunner, p *fakeProber, installedCLIs ...string) *Collector {
	return &Collector{
		Runner:   r,
		Prober:   p,
		LookPath: installed(installedCLIs...),
		Getenv:   envOf(map[string]string{"HOME": home}),
		Now:      fixedNow,
	}
}

// Seven CLIs, every state: installed + configured, configured via env, not
// configured, undeterminable, hung/failed, and missing.
func TestCollectCLIStatusMapping(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home+"/.pi/agent/auth.json", `{"openrouter":{"type":"api_key","key":"`+secretMarker+`"}}`)
	writeFile(t, home+"/.config/gh/hosts.yml", "github.com:\n    user: someone\n    oauth_token: "+secretMarker+"\n")
	// No Cursor auth file; Codex has only a config.toml (custom provider or
	// keyring is possible) so it cannot be judged.
	writeFile(t, home+"/.codex/config.toml", "model = \"x\"\n")

	runner := &fakeRunner{
		out: map[string]string{
			"/fake/bin/pi":    "1.5.0\n",
			"/fake/bin/codex": "codex-cli 0.165.0\n",
			"/fake/bin/agent": "2026.12.02-8b70b6c\n",
			"/fake/bin/gh":    "gh version 2.104.0 (2026-11-12)\nhttps://github.com/cli/cli/releases/tag/v2.104.0\n",
			"/fake/bin/gog":   "no version here, token " + secretMarker + "\n",
			"/fake/bin/glab":  "glab 1.2.3\n",
		},
		hang: map[string]bool{"/fake/bin/opencode": true},
	}
	c := baseCollector(home, runner, &fakeProber{}, "pi", "codex", "agent", "opencode", "gh", "gog")

	// Shorten the per-command timeout so the hung CLI does not stall the test.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	oldTimeout := versionTimeout
	versionTimeout = 300 * time.Millisecond
	t.Cleanup(func() { versionTimeout = oldTimeout })

	snap, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.CLIs) != 7 {
		t.Fatalf("want 7 CLIs, got %d", len(snap.CLIs))
	}

	cases := []struct {
		id        string
		installed bool
		version   string
		auth      AuthState
		label     string
	}{
		{"pi", true, "v1.5.0", AuthConfiguredUnverified, "已配置 · 未验证"},
		{"codex", true, "v0.165.0", AuthUnknown, "无法判断"},
		{"cursor", true, "v2026.12.02-8b70b6c", AuthNotConfigured, "未配置"},
		{"opencode", true, Unknown, AuthUnknown, "无法判断"}, // timed out
		{"gh", true, "v2.104.0", AuthConfiguredUnverified, "已配置 · 未验证"},
		{"glab", false, "", AuthNone, "—"},
		{"gog", true, Unknown, AuthUnknown, "无法判断"}, // output without a version
	}
	for _, tc := range cases {
		got := byID(t, snap, tc.id)
		if got.Installed != tc.installed || got.Version != tc.version || got.Auth != tc.auth || got.AuthLabel != tc.label {
			t.Errorf("%s = %+v, want installed=%v version=%q auth=%q label=%q", tc.id, got, tc.installed, tc.version, tc.auth, tc.label)
		}
	}

	// Groups and order are fixed.
	wantGroups := []string{GroupAgent, GroupAgent, GroupAgent, GroupAgent, GroupService, GroupService, GroupService}
	for i, c := range snap.CLIs {
		if c.Group != wantGroups[i] {
			t.Errorf("CLI %d (%s) group = %q, want %q", i, c.ID, c.Group, wantGroups[i])
		}
	}

	// Attention counts are computed from these results: glab missing; cursor
	// not configured; codex, opencode and gog undeterminable.
	if got, want := snap.Attention, (Attention{NotInstalled: 1, NotConfigured: 1, Unknown: 3}); got != want {
		t.Errorf("Attention = %+v, want %+v", got, want)
	}

	// Neither credentials nor raw command output reach the snapshot.
	data, _ := json.Marshal(snap)
	for _, leak := range []string{secretMarker, "someone", "releases/tag", "no version here"} {
		if strings.Contains(string(data), leak) {
			t.Errorf("snapshot leaks %q: %s", leak, data)
		}
	}
}

// Only the fixed executables and arguments are ever run.
func TestCollectRunsOnlyFixedCommands(t *testing.T) {
	runner := &fakeRunner{out: map[string]string{}}
	c := baseCollector(t.TempDir(), runner, &fakeProber{}, "pi", "codex", "cursor-agent", "opencode", "gh", "glab", "gog")
	if _, err := c.Collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"--version": true, "version": true}
	if len(runner.calls) == 0 {
		t.Fatal("no probes ran")
	}
	for _, call := range runner.calls {
		if !strings.HasPrefix(call.path, "/fake/bin/") {
			t.Errorf("unexpected executable %q", call.path)
		}
		if len(call.args) != 1 || !allowed[call.args[0]] {
			t.Errorf("unexpected args %q for %s", call.args, call.path)
		}
	}
	// Cursor CLI is found under its second name.
	found := false
	for _, call := range runner.calls {
		found = found || call.path == "/fake/bin/cursor-agent"
	}
	if !found {
		t.Error("cursor-agent fallback name was not probed")
	}
}

// A CLI that exits non-zero is installed but its state is not claimed.
func TestCollectFailedCLIIsUnknown(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home+"/.config/cursor/auth.json", `{"accessToken":"`+secretMarker+`"}`)
	runner := &fakeRunner{fail: map[string]bool{"/fake/bin/agent": true}}
	c := baseCollector(home, runner, &fakeProber{}, "agent")
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := byID(t, snap, "cursor")
	if !got.Installed || got.Version != Unknown || got.Auth != AuthUnknown {
		t.Fatalf("cursor = %+v", got)
	}
}

func TestCollectFallbackVersionArgs(t *testing.T) {
	// gog: `--version` fails, `version` works.
	runner := &fakeRunner{out: map[string]string{"/fake/bin/gog": "gog 0.9.1\n"}}
	calls := 0
	wrapped := runnerFunc(func(ctx context.Context, path string, args []string) (string, error) {
		calls++
		if args[0] == "--version" {
			return "", errors.New("unknown flag")
		}
		return runner.Run(ctx, path, args)
	})
	c := baseCollector(t.TempDir(), runner, &fakeProber{}, "gog")
	c.Runner = wrapped
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := byID(t, snap, "gog"); got.Version != "v0.9.1" || got.Auth != AuthUnknown {
		t.Fatalf("gog = %+v", got)
	}
}

type runnerFunc func(context.Context, string, []string) (string, error)

func (f runnerFunc) Run(ctx context.Context, p string, a []string) (string, error) {
	return f(ctx, p, a)
}

// A cancelled check is an error, not a page full of "unknown".
func TestCollectCancelledIsError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := baseCollector(t.TempDir(), &fakeRunner{}, &fakeProber{}, "gh")
	if snap, err := c.Collect(ctx); err == nil || snap != nil {
		t.Fatalf("got %v, %v; want error", snap, err)
	}
}

// Cursor CLI installed while the Cursor API is off is a valid combination,
// and each service state maps independently.
func TestCollectServiceStates(t *testing.T) {
	prober := &fakeProber{codes: map[int]int{30141: 401}}
	c := baseCollector(t.TempDir(), &fakeRunner{out: map[string]string{"/fake/bin/agent": "2026.12.02-8b70b6c"}}, prober, "agent")
	c.Services = []ServiceSpec{
		{ID: "pi-web", Name: "Pi Web", Purpose: "浏览器工作台", Path: "/", Registered: true, LoopbackPort: 30141},
		{ID: "pi-api", Name: "Pi API", Purpose: "x", Path: "/butterbox.pi.v1.PiService/", Registered: true, Auth: AuthBearer},
		{ID: "box-mcp", Name: "Box MCP", Purpose: "y", Path: "/mcp", Registered: true, Auth: AuthBearer,
			BoxMCP: true, BoxTools: []string{"ReadFile", "WriteFile", "ExecCommand"}, BoxPrompts: []string{"exec_task"}},
		{ID: "cursor-api", Name: "Cursor API", Purpose: "z", Path: "", Registered: false, Auth: AuthBearer},
		{ID: "linear", Name: "Linear Agent", Purpose: "w", Path: "/linear/webhook", Registered: true, Auth: AuthSignature},
	}
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]EntryState{
		"pi-web":     EntryRequiresAuth, // 401 means "requires auth", not "healthy"
		"pi-api":     EntryRequiresAuth,
		"box-mcp":    EntryRequiresAuth,
		"cursor-api": EntryNotFound,
		"linear":     EntryRequiresAuth,
	}
	for id, state := range want {
		if got := serviceByID(t, snap, id); got.State != state || got.Label != state.Label() {
			t.Errorf("%s = %q (%s), want %q", id, got.State, got.Label, state)
		}
	}
	if got := serviceByID(t, snap, "cursor-api"); got.Path != "" {
		t.Errorf("a service with no entry point should show no path, got %q", got.Path)
	}
	if cur := byID(t, snap, "cursor"); !cur.Installed {
		t.Error("Cursor CLI should be installed while Cursor API is off")
	}

	// Box MCP is described in the "other agents -> this box" direction with
	// the existing tools and prompt, in that order.
	box := serviceByID(t, snap, "box-mcp")
	if box.Direction != "其他 Agent → 这台 Box" ||
		strings.Join(box.Tools, ",") != "ReadFile,WriteFile,ExecCommand" ||
		strings.Join(box.Prompts, ",") != "exec_task" {
		t.Errorf("box mcp = %+v", box)
	}
	if other := serviceByID(t, snap, "pi-api"); other.Direction != "" || len(other.Tools) != 0 {
		t.Errorf("only Box MCP carries a tool list: %+v", other)
	}

	// Only the Pi Web entry was probed, and only on its own port.
	if len(prober.ports) != 1 || prober.ports[0] != 30141 {
		t.Errorf("probed ports = %v, want [30141]", prober.ports)
	}
}

func TestObserveServiceMapping(t *testing.T) {
	tests := []struct {
		name  string
		spec  ServiceSpec
		code  int
		err   error
		want  EntryState
		probe bool
	}{
		{"not registered", ServiceSpec{Registered: false, Auth: AuthBearer}, 0, nil, EntryNotFound, false},
		{"bearer", ServiceSpec{Registered: true, Auth: AuthBearer}, 0, nil, EntryRequiresAuth, false},
		{"signature", ServiceSpec{Registered: true, Auth: AuthSignature}, 0, nil, EntryRequiresAuth, false},
		{"no auth info", ServiceSpec{Registered: true}, 0, nil, EntryUnknown, false},
		{"loopback 200 is a login page", ServiceSpec{Registered: true, LoopbackPort: 1}, 200, nil, EntryLoginPage, true},
		{"loopback redirect is a login page", ServiceSpec{Registered: true, LoopbackPort: 1}, 302, nil, EntryLoginPage, true},
		{"loopback 401 requires auth", ServiceSpec{Registered: true, LoopbackPort: 1}, 401, nil, EntryRequiresAuth, true},
		{"loopback 403 requires auth", ServiceSpec{Registered: true, LoopbackPort: 1}, 403, nil, EntryRequiresAuth, true},
		{"loopback 404 does not say it is broken", ServiceSpec{Registered: true, LoopbackPort: 1}, 404, nil, EntryUnknown, true},
		{"loopback 500 is unknown", ServiceSpec{Registered: true, LoopbackPort: 1}, 500, nil, EntryUnknown, true},
		{"loopback refused is unknown", ServiceSpec{Registered: true, LoopbackPort: 1}, 0, errors.New("refused"), EntryUnknown, true},
		{"disabled Pi Web is never probed", ServiceSpec{Registered: false, LoopbackPort: 1}, 200, nil, EntryNotFound, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakeProber{codes: map[int]int{1: tc.code}, errs: map[int]error{1: tc.err}}
			got := observeService(context.Background(), tc.spec, p)
			if got.State != tc.want {
				t.Errorf("state = %q, want %q", got.State, tc.want)
			}
			if probed := len(p.ports) > 0; probed != tc.probe {
				t.Errorf("probed = %v, want %v", probed, tc.probe)
			}
		})
	}
}
