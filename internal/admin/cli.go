package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// credState is what a local credential file says.
type credState int

const (
	// credAbsent: the file does not exist.
	credAbsent credState = iota
	// credEmpty: the file exists and is recognizably empty (for example `{}`
	// or a pretty-printed empty object).
	credEmpty
	// credFound: the file holds at least one credential entry.
	credFound
	// credUnknown: unreadable, not a regular file, malformed, or a structure
	// that is not recognized.
	credUnknown
)

// jsonObject reads a small credential file as a JSON object, keeping only the
// top-level members as raw values. The values are inspected for emptiness and
// then dropped; they are never returned or logged.
func jsonObject(path string) (map[string]json.RawMessage, credState) {
	if path == "" {
		return nil, credUnknown // the directory is not known
	}
	data, err := readRegular(path, maxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, credAbsent
		}
		return nil, credUnknown
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, credUnknown
	}
	return obj, credEmpty
}

// blank reports whether a raw JSON value holds nothing: null, "", an empty
// object or an empty array, however it is formatted.
func blank(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", `""`:
		return true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		return len(obj) == 0
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		return len(arr) == 0
	}
	return false
}

// nonBlankString reports whether raw is a JSON string with content.
func nonBlankString(raw json.RawMessage) bool {
	var s string
	return json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != ""
}

// hasMember reports whether raw is an object with at least one non-blank member.
func hasMember(raw json.RawMessage) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	for _, v := range obj {
		if !blank(v) {
			return true
		}
	}
	return false
}

// providerCredentials reads an `auth.json` shaped as { "<provider>": { ...credential... } }
// (Pi, OpenCode).
func providerCredentials(path string) credState {
	obj, st := jsonObject(path)
	if st != credEmpty {
		return st
	}
	for _, v := range obj {
		if blank(v) {
			continue
		}
		if hasMember(v) {
			return credFound
		}
		return credUnknown // a non-empty entry of a shape we do not know
	}
	return credEmpty
}

// codexCredentials reads Codex's auth.json: an API key, or a tokens object.
func codexCredentials(path string) credState {
	obj, st := jsonObject(path)
	if st != credEmpty {
		return st
	}
	if k, ok := obj["OPENAI_API_KEY"]; ok && nonBlankString(k) {
		return credFound
	}
	if t, ok := obj["tokens"]; ok && hasMember(t) {
		return credFound
	}
	for _, v := range obj {
		if !blank(v) {
			// Metadata only (for example a refresh timestamp), or a shape we
			// do not know: not evidence either way.
			return credUnknown
		}
	}
	return credEmpty
}

// cursorCredentials reads the Cursor CLI's auth.json: access or refresh token.
func cursorCredentials(path string) credState {
	obj, st := jsonObject(path)
	if st != credEmpty {
		return st
	}
	for _, key := range []string{"accessToken", "refreshToken"} {
		if v, ok := obj[key]; ok && nonBlankString(v) {
			return credFound
		}
	}
	for _, v := range obj {
		if !blank(v) {
			return credUnknown
		}
	}
	return credEmpty
}

// piModelsHaveKey reports whether Pi's models.json gives any provider an
// inline apiKey (which may itself be a variable name or a command).
func piModelsHaveKey(path string) credState {
	if path == "" {
		return credUnknown
	}
	data, err := readRegular(path, maxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return credAbsent
		}
		return credUnknown
	}
	var cfg struct {
		Providers map[string]struct {
			APIKey string `json:"apiKey"`
		} `json:"providers"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return credUnknown
	}
	for _, p := range cfg.Providers {
		if strings.TrimSpace(p.APIKey) != "" {
			return credFound
		}
	}
	return credEmpty
}

// fileExists reports whether path exists: credAbsent, credFound, or
// credUnknown when that cannot be told.
func fileExists(path string) credState {
	if path == "" {
		return credUnknown
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return credAbsent
		}
		return credUnknown
	}
	return credFound
}

// providerKeys are API-key and token variables that Pi documents (providers.md)
// plus the common ones OpenCode reads. Only their presence is checked, and
// only as positive evidence: the list can never be complete (Pi also accepts
// ambient cloud credentials, for example), so an empty environment never
// proves that nothing is configured.
var providerKeys = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN",
	"ANT_LING_API_KEY", "OPENAI_API_KEY", "DEEPSEEK_API_KEY", "NVIDIA_API_KEY",
	"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY",
	"COPILOT_GITHUB_TOKEN", "MISTRAL_API_KEY", "GROQ_API_KEY", "CEREBRAS_API_KEY",
	"XAI_API_KEY", "OPENROUTER_API_KEY", "AI_GATEWAY_API_KEY", "ZAI_API_KEY",
	"ZAI_CODING_CN_API_KEY", "OPENCODE_API_KEY", "RADIUS_API_KEY",
	"TYPESAFE_API_KEY", "HF_TOKEN", "FIREWORKS_API_KEY", "TOGETHER_API_KEY",
	"BASETEN_API_KEY", "KIMI_API_KEY", "META_API_KEY", "MINIMAX_API_KEY",
	"MINIMAX_CN_API_KEY", "MOONSHOT_API_KEY", "QWEN_TOKEN_PLAN_API_KEY",
	"QWEN_TOKEN_PLAN_CN_API_KEY", "XIAOMI_API_KEY", "XIAOMI_TOKEN_PLAN_CN_API_KEY",
	"XIAOMI_TOKEN_PLAN_AMS_API_KEY", "XIAOMI_TOKEN_PLAN_SGP_API_KEY",
	"AZURE_OPENAI_API_KEY", "AWS_BEARER_TOKEN_BEDROCK", "AWS_ACCESS_KEY_ID", "AWS_PROFILE",
}

// authPi: positive evidence is a credential in <agent-dir>/auth.json, an
// inline apiKey in models.json, or a documented provider variable. Pi also
// takes ambient cloud credentials, workload identity and `!command` keys, so
// finding none of that never proves "not configured": it is 无法判断.
func authPi(e *authEnv) AuthState {
	dir := e.override("PI_CODING_AGENT_DIR")
	if dir == "" {
		dir = e.homePath(".pi", "agent")
	}
	if dir != "" {
		if providerCredentials(filepath.Join(dir, "auth.json")) == credFound ||
			piModelsHaveKey(filepath.Join(dir, "models.json")) == credFound {
			return AuthConfiguredUnverified
		}
	}
	if e.has(providerKeys...) {
		return AuthConfiguredUnverified
	}
	return AuthUnknown
}

// authCodex: a credential in auth.json under CODEX_HOME, or an API key
// variable. "Not configured" needs auth.json to be absent or recognizably
// empty and no config.toml (which can select keyring storage or a custom
// provider).
func authCodex(e *authEnv) AuthState {
	dir := e.override("CODEX_HOME")
	if dir == "" {
		dir = e.homePath(".codex")
	}
	if dir == "" {
		return AuthUnknown
	}
	st := codexCredentials(filepath.Join(dir, "auth.json"))
	if st == credFound || e.has("OPENAI_API_KEY", "CODEX_API_KEY") {
		return AuthConfiguredUnverified
	}
	if st == credUnknown {
		return AuthUnknown
	}
	if fileExists(filepath.Join(dir, "config.toml")) != credAbsent {
		return AuthUnknown
	}
	return AuthNotConfigured
}

// authCursor: `agent login` writes auth.json under the XDG config dir;
// headless use sets CURSOR_API_KEY. Those are the only two mechanisms.
func authCursor(e *authEnv) AuthState {
	if e.has("CURSOR_API_KEY", "CURSOR_AUTH_TOKEN") {
		return AuthConfiguredUnverified
	}
	switch cursorCredentials(e.xdgConfig("cursor", "auth.json")) {
	case credFound:
		return AuthConfiguredUnverified
	case credAbsent, credEmpty:
		return AuthNotConfigured
	default:
		return AuthUnknown
	}
}

// authOpenCode: a credential in the XDG data dir's auth.json, or a provider
// variable. OpenCode reads far more providers from the environment and its
// config than can be listed, so anything else is 无法判断.
func authOpenCode(e *authEnv) AuthState {
	if providerCredentials(e.xdgData("opencode", "auth.json")) == credFound || e.has(providerKeys...) {
		return AuthConfiguredUnverified
	}
	return AuthUnknown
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
	data, err := readRegular(path, 256<<10)
	return string(data), err
}
