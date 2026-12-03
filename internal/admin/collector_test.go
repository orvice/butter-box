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
	prober := &fakeProber{results: map[int]ProbeResult{30141: {Status: 401}}}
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
	pw := ServiceSpec{Registered: true, LoopbackPort: 1}
	tests := []struct {
		name  string
		spec  ServiceSpec
		res   ProbeResult
		err   error
		want  EntryState
		label string
		probe bool
	}{
		{"not registered", ServiceSpec{Registered: false, Auth: AuthBearer}, ProbeResult{}, nil, EntryNotFound, "未发现入口", false},
		{"bearer", ServiceSpec{Registered: true, Auth: AuthBearer}, ProbeResult{}, nil, EntryRequiresAuth, "入口要求认证", false},
		{"signature", ServiceSpec{Registered: true, Auth: AuthSignature}, ProbeResult{}, nil, EntryRequiresAuth, "入口要求认证", false},
		{"no auth info", ServiceSpec{Registered: true}, ProbeResult{}, nil, EntryUnknown, "无法判断", false},
		{"disabled Pi Web is never probed", ServiceSpec{Registered: false, LoopbackPort: 1}, ProbeResult{Status: 200}, nil, EntryNotFound, "未发现入口", false},
		// Pi Web: the label claims no more than the evidence.
		{"2xx with a password field", pw, ProbeResult{Status: 200, LoginForm: true}, nil, EntryLoginPage, "登录页可访问", true},
		{"2xx without one is only a response", pw, ProbeResult{Status: 200}, nil, EntryResponds, "入口响应", true},
		{"redirect to a login path", pw, ProbeResult{Status: 302, Location: "/login?next=/"}, nil, EntryLoginRedirect, "跳转至登录", true},
		{"redirect to a login URL on loopback", pw, ProbeResult{Status: 302, Location: "http://127.0.0.1:30141/auth/signin"}, nil, EntryLoginRedirect, "跳转至登录", true},
		{"redirect elsewhere on this host", pw, ProbeResult{Status: 301, Location: "/app/"}, nil, EntryResponds, "入口响应", true},
		{"redirect to an external login is not claimed", pw, ProbeResult{Status: 302, Location: "https://sso.example.com/login"}, nil, EntryResponds, "入口响应", true},
		{"401 requires auth", pw, ProbeResult{Status: 401}, nil, EntryRequiresAuth, "入口要求认证", true},
		{"403 requires auth", pw, ProbeResult{Status: 403}, nil, EntryRequiresAuth, "入口要求认证", true},
		{"404 does not say it is broken", pw, ProbeResult{Status: 404}, nil, EntryUnknown, "无法判断", true},
		{"500 is unknown", pw, ProbeResult{Status: 500}, nil, EntryUnknown, "无法判断", true},
		{"refused is unknown", pw, ProbeResult{}, errors.New("refused"), EntryUnknown, "无法判断", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakeProber{results: map[int]ProbeResult{1: tc.res}, errs: map[int]error{1: tc.err}}
			got := observeService(context.Background(), tc.spec, p)
			if got.State != tc.want || got.Label != tc.label {
				t.Errorf("state = %q (%s), want %q (%s)", got.State, got.Label, tc.want, tc.label)
			}
			if probed := len(p.ports) > 0; probed != tc.probe {
				t.Errorf("probed = %v, want %v", probed, tc.probe)
			}
		})
	}
}

// A check that cannot finish by its deadline fails as a whole, even when the
// stall is in a file read or the Pi Web lookup rather than a CLI probe.
func TestCollectDeadlineCoversEverything(t *testing.T) {
	old := collectTimeout
	collectTimeout = 300 * time.Millisecond
	t.Cleanup(func() { collectTimeout = old })

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	c := baseCollector(t.TempDir(), &fakeRunner{}, &fakeProber{})
	c.LookPath = func(name string) (string, error) {
		if name == "pi-web" {
			<-release // the version lookup hangs
		}
		return "", errors.New("not found")
	}

	start := time.Now()
	snap, err := c.Collect(context.Background())
	if err == nil || snap != nil {
		t.Fatalf("got %v, %v; want a deadline error", snap, err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Collect took %s, the deadline did not apply", elapsed)
	}
}
