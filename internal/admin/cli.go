package admin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// versionTimeout bounds one `<cli> --version` run. It is a variable only so
// tests can shorten it.
var versionTimeout = 5 * time.Second

const (
	// maxProbeOutput caps what is read from a probe; the output is only ever
	// scanned for a version token and is never returned.
	maxProbeOutput = 64 << 10
)

// Runner runs a fixed local command and returns its combined output. It is
// the only way the page executes anything, and only with arguments from the
// built-in table below.
type Runner interface {
	Run(ctx context.Context, path string, args []string) (string, error)
}

// cliSpec describes one inspected CLI. Commands and arguments are fixed:
// nothing from a request or from the environment is placed in them, and no
// shell is involved.
type cliSpec struct {
	id, name, group string
	// commands are the executable names to look for, in order.
	commands []string
	// versionArgs are the argument lists to try, in order.
	versionArgs [][]string
	auth        func(*authEnv) AuthState
}

func cliSpecs(piBin string) []cliSpec {
	if strings.TrimSpace(piBin) == "" {
		piBin = "pi"
	}
	return []cliSpec{
		{id: "pi", name: "Pi", group: GroupAgent, commands: []string{piBin}, versionArgs: [][]string{{"--version"}}, auth: authPi},
		{id: "codex", name: "Codex", group: GroupAgent, commands: []string{"codex"}, versionArgs: [][]string{{"--version"}}, auth: authCodex},
		{id: "cursor", name: "Cursor CLI", group: GroupAgent, commands: []string{"agent", "cursor-agent"}, versionArgs: [][]string{{"--version"}}, auth: authCursor},
		{id: "opencode", name: "OpenCode", group: GroupAgent, commands: []string{"opencode"}, versionArgs: [][]string{{"--version"}}, auth: authOpenCode},
		{id: "gh", name: "gh", group: GroupService, commands: []string{"gh"}, versionArgs: [][]string{{"--version"}}, auth: authGH},
		{id: "glab", name: "glab", group: GroupService, commands: []string{"glab"}, versionArgs: [][]string{{"--version"}}, auth: authGlab},
		{id: "gog", name: "gog", group: GroupService, commands: []string{"gog"}, versionArgs: [][]string{{"--version"}, {"version"}}, auth: authGog},
	}
}

// versionRe finds a version token such as 1.5.0, 0.165.0 or 2026.12.02-8b70b6c.
var versionRe = regexp.MustCompile(`\d+(?:\.\d+){1,3}(?:-[0-9A-Za-z][0-9A-Za-z.\-]*)?`)

// parseVersion extracts the first version token from command output. Only
// the token is kept; the rest of the output is dropped.
func parseVersion(out string) string {
	m := versionRe.FindString(out)
	if m == "" || len(m) > 40 {
		return ""
	}
	return "v" + m
}

// checkCLI inspects one CLI.
func checkCLI(ctx context.Context, spec cliSpec, env *authEnv, lookPath func(string) (string, error), run Runner) CLIStatus {
	st := CLIStatus{ID: spec.id, Name: spec.name, Group: spec.group}

	var path string
	for _, name := range spec.commands {
		if p, err := lookPath(name); err == nil && p != "" {
			path = p
			break
		}
	}
	if path == "" {
		st.Auth, st.AuthLabel = AuthNone, AuthNone.Label()
		return st
	}
	st.Installed = true
	st.Version = Unknown

	// execOK is true when at least one attempt ran to completion; a CLI that
	// cannot be run (timeout, crash, non-zero exit) leaves its state unknown.
	execOK := false
	for _, args := range spec.versionArgs {
		cctx, cancel := context.WithTimeout(ctx, versionTimeout)
		out, err := run.Run(cctx, path, args)
		cancel()
		if err != nil {
			continue
		}
		execOK = true
		if v := parseVersion(out); v != "" {
			st.Version = v
			break
		}
	}

	if execOK {
		st.Auth = spec.auth(env)
	} else {
		st.Auth = AuthUnknown
	}
	st.AuthLabel = st.Auth.Label()
	return st
}

// execRunner runs real commands with a minimal environment: no credentials
// are passed in, update checks and network use are switched off where the
// CLI documents a switch, and the process group is killed on timeout.
type execRunner struct{}

// childEnvKeys are the only variables copied to a probe. Paths that locate
// configuration are included so the CLI reads the same files; secrets are not.
var childEnvKeys = []string{
	"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
	"PI_CODING_AGENT_DIR", "CODEX_HOME", "GH_CONFIG_DIR", "GLAB_CONFIG_DIR",
	"NVM_DIR", "NODE_PATH",
}

func childEnv() []string {
	env := make([]string, 0, len(childEnvKeys)+6)
	for _, k := range childEnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env,
		"PI_OFFLINE=1",
		"PI_SKIP_VERSION_CHECK=1",
		"GH_NO_UPDATE_NOTIFIER=1",
		"NO_UPDATE_NOTIFIER=1",
		"CI=1",
		"NO_COLOR=1",
	)
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil // never fail the child on a full buffer
}

func (execRunner) Run(ctx context.Context, path string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = childEnv()
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 500 * time.Millisecond

	out := &limitedBuffer{max: maxProbeOutput}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("command failed")
	}
	return out.buf.String(), nil
}

// ----- local authentication state -----

// authEnv gives the auth checks read-only access to the environment and the
// home directory. It is built once per check so tests can substitute both.
type authEnv struct {
	getenv func(string) string
	home   string
}

func newAuthEnv(getenv func(string) string) *authEnv {
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	return &authEnv{getenv: getenv, home: home}
}

func (e *authEnv) has(keys ...string) bool {
	for _, k := range keys {
		if strings.TrimSpace(e.getenv(k)) != "" {
			return true
		}
	}
	return false
}

// override returns the directory named by an environment variable, if set.
func (e *authEnv) override(key string) string {
	return strings.TrimSpace(e.getenv(key))
}

// homePath joins parts under the home directory ("" when it is unknown).
func (e *authEnv) homePath(parts ...string) string {
	if e.home == "" {
		return ""
	}
	return filepath.Join(append([]string{e.home}, parts...)...)
}

func (e *authEnv) xdgConfig(parts ...string) string {
	if v := strings.TrimSpace(e.getenv("XDG_CONFIG_HOME")); v != "" {
		return filepath.Join(append([]string{v}, parts...)...)
	}
	if e.home == "" {
		return ""
	}
	return filepath.Join(append([]string{e.home, ".config"}, parts...)...)
}

func (e *authEnv) xdgData(parts ...string) string {
	if v := strings.TrimSpace(e.getenv("XDG_DATA_HOME")); v != "" {
		return filepath.Join(append([]string{v}, parts...)...)
	}
	if e.home == "" {
		return ""
	}
	return filepath.Join(append([]string{e.home, ".local", "share"}, parts...)...)
}

type fileKind int

const (
	fileAbsent fileKind = iota
	fileEmpty           // exists, but holds nothing that could be a credential
	filePresent
	fileError // could not tell (permissions, not a regular file, ...)
)

// credentialFile reports whether path is a non-trivial regular file without
// reading it, so credential contents never enter memory. `{}` and empty
// files count as empty.
func credentialFile(path string) fileKind {
	if path == "" {
		return fileError
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileAbsent
		}
		return fileError
	}
	if !info.Mode().IsRegular() {
		return fileError
	}
	if info.Size() <= 2 {
		return fileEmpty
	}
	return filePresent
}

// existsKind reports whether path exists at all.
func existsKind(path string) fileKind {
	if path == "" {
		return fileError
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileAbsent
		}
		return fileError
	}
	return filePresent
}

// providerKeys are API-key variables for the model providers Pi and OpenCode
// can read from the environment. Only their presence is checked.
var providerKeys = []string{
	"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY",
	"GOOGLE_GENERATIVE_AI_API_KEY", "OPENROUTER_API_KEY", "GROQ_API_KEY",
	"XAI_API_KEY", "MISTRAL_API_KEY", "DEEPSEEK_API_KEY", "CEREBRAS_API_KEY",
	"AZURE_OPENAI_API_KEY", "ZAI_API_KEY", "MOONSHOT_API_KEY",
}

// authPi: credentials live in <agent-dir>/auth.json or provider variables.
// Without either, models.json may still point at keyless or inline-key
// providers, so only a missing models.json makes "not configured" reliable.
func authPi(e *authEnv) AuthState {
	dir := e.override("PI_CODING_AGENT_DIR")
	if dir == "" {
		dir = e.homePath(".pi", "agent")
	}
	if dir == "" {
		return AuthUnknown
	}
	switch credentialFile(filepath.Join(dir, "auth.json")) {
	case filePresent:
		return AuthConfiguredUnverified
	case fileError:
		return AuthUnknown
	}
	if e.has(providerKeys...) {
		return AuthConfiguredUnverified
	}
	switch existsKind(filepath.Join(dir, "models.json")) {
	case fileAbsent:
		return AuthNotConfigured
	default:
		return AuthUnknown
	}
}

// authCodex: auth.json under CODEX_HOME, or an API key variable. A config
// file can select a custom provider or keyring storage, which cannot be
// judged locally.
func authCodex(e *authEnv) AuthState {
	dir := e.override("CODEX_HOME")
	if dir == "" {
		dir = e.homePath(".codex")
	}
	if dir == "" {
		return AuthUnknown
	}
	switch credentialFile(filepath.Join(dir, "auth.json")) {
	case filePresent:
		return AuthConfiguredUnverified
	case fileError:
		return AuthUnknown
	}
	if e.has("OPENAI_API_KEY", "CODEX_API_KEY") {
		return AuthConfiguredUnverified
	}
	switch existsKind(filepath.Join(dir, "config.toml")) {
	case fileAbsent:
		return AuthNotConfigured
	default:
		return AuthUnknown
	}
}

// authCursor: `agent login` writes auth.json under the XDG config dir;
// headless use sets CURSOR_API_KEY. Those are the only two mechanisms.
func authCursor(e *authEnv) AuthState {
	if e.has("CURSOR_API_KEY", "CURSOR_AUTH_TOKEN") {
		return AuthConfiguredUnverified
	}
	switch credentialFile(e.xdgConfig("cursor", "auth.json")) {
	case filePresent:
		return AuthConfiguredUnverified
	case fileAbsent, fileEmpty:
		return AuthNotConfigured
	default:
		return AuthUnknown
	}
}

// authOpenCode: auth.json in the XDG data dir, or provider variables; a
// config file can add providers that cannot be judged locally.
func authOpenCode(e *authEnv) AuthState {
	switch credentialFile(e.xdgData("opencode", "auth.json")) {
	case filePresent:
		return AuthConfiguredUnverified
	case fileError:
		return AuthUnknown
	}
	if e.has(providerKeys...) {
		return AuthConfiguredUnverified
	}
	for _, name := range []string{"opencode.json", "opencode.jsonc", "config.json"} {
		switch existsKind(e.xdgConfig("opencode", name)) {
		case filePresent, fileError:
			return AuthUnknown
		}
	}
	return AuthNotConfigured
}

var hostKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.\-]*:\s*$`)

// authGH: token variables, or at least one host in hosts.yml (also written
// when the token itself is kept in the system keyring).
func authGH(e *authEnv) AuthState {
	if e.has("GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN") {
		return AuthConfiguredUnverified
	}
	dir := e.override("GH_CONFIG_DIR")
	if dir == "" {
		dir = e.xdgConfig("gh")
	}
	if dir == "" {
		return AuthUnknown
	}
	data, err := readSmall(filepath.Join(dir, "hosts.yml"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return AuthNotConfigured
	case err != nil:
		return AuthUnknown
	}
	for _, line := range strings.Split(data, "\n") {
		if hostKeyRe.MatchString(strings.TrimRight(line, "\r")) {
			return AuthConfiguredUnverified
		}
	}
	return AuthNotConfigured
}

var glabTokenRe = regexp.MustCompile(`(?m)^\s*token:\s*(\S.*?)\s*$`)

// authGlab: token variables or a token in config.yml. With keyring storage
// the file holds no token, so an existing config without one is unknown.
func authGlab(e *authEnv) AuthState {
	if e.has("GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN") {
		return AuthConfiguredUnverified
	}
	dir := e.override("GLAB_CONFIG_DIR")
	if dir == "" {
		dir = e.xdgConfig("glab-cli")
	}
	if dir == "" {
		return AuthUnknown
	}
	data, err := readSmall(filepath.Join(dir, "config.yml"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return AuthNotConfigured
	case err != nil:
		return AuthUnknown
	}
	for _, m := range glabTokenRe.FindAllStringSubmatch(data, -1) {
		switch strings.Trim(m[1], `"'`) {
		case "", "!!null", "null", "~":
		default:
			return AuthConfiguredUnverified
		}
	}
	return AuthUnknown
}

// authGog: tokens live in the platform keyring by default, which cannot be
// inspected without invoking gog or the keyring. There is no reliable,
// side-effect-free local check, so the state is never claimed.
func authGog(*authEnv) AuthState { return AuthUnknown }

// readSmall reads a small text file for scanning. Callers only look at its
// structure and never return any part of it.
func readSmall(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 256<<10))
	return string(data), err
}
