# ButterBox

ButterBox is a personal VM for agents, exposed over MCP and built with [github.com/modelcontextprotocol/go-sdk](https://github.com/modelcontextprotocol/go-sdk). It ships as an Ubuntu-based container image with common toolchains and CLI tools pre-installed — an always-on machine your agent can drive, isolated from where the agent itself runs, with a home directory that persists across sessions.

It exposes a `streamable HTTP` endpoint and provides 3 tools by default:

- `ReadFile`
- `WriteFile`
- `ExecCommand`

It also provides an MCP prompt:

- `exec_task` — instructions for completing a task on the VM; optional `task` argument appends the concrete task to carry out

It is designed to run well inside Docker, with environment variables for the listen address, workspace root, and bearer token authentication.

## Pre-installed Environment

The container image is based on `ubuntu:24.04`, runs as the non-root user `butterbox` (with passwordless `sudo`, so `sudo apt-get install` works), and ships with:

- **Node.js** 24 LTS (NodeSource) + npm, global installs go to `~/.npm-global`
- **Python** 3.12 + pip + venv (`PIP_BREAK_SYSTEM_PACKAGES=1`, so `pip install` works out of the box)
- **Go** 1.27.1 toolchain (`GOPATH=~/go`, `~/go/bin` on `PATH`)
- Common CLI tools: `git`, `curl`, `wget`, `jq`, `ripgrep`, `unzip`, `zip`, `build-essential`, `openssh-client`, `vim`, `kubectl`
- Cloud tools: `aws` (AWS CLI v2), `gcloud` (Google Cloud CLI), `rclone`, `logcli` (Grafana Loki)
- Dev platform CLIs: `gh` (GitHub), `glab` (GitLab), [`op`](https://developer.1password.com/docs/cli/) (1Password), `gog`, `td` (Todoist)
- Coding agent CLIs: `codex`, [`agent`](https://cursor.com/docs/cli/overview) / `cursor-agent` (Cursor CLI, pinned to `2026.10.01-e373342`), `opencode` (`/usr/bin/opencode`), `pi`, `pi-web` ([@agegr/pi-web](https://github.com/agegr/pi-web), browser UI for `pi`)
- [`gws`](https://github.com/googleworkspace/cli) — Google Workspace CLI (Drive, Gmail, Calendar, Sheets, and more)
- Plain-text accounting: [`beancount`](https://github.com/beancount/beancount) (`bean-check`, `bean-format`, …) and [`fava`](https://github.com/beancount/fava) web UI with the [`fava-dashboards`](https://github.com/andreasgerstmayr/fava-dashboards) extension, installed in the `/opt/beancount` venv (add more extensions with `/opt/beancount/bin/pip install ...`). Run `fava --host 0.0.0.0 -p 5000 main.bean` and publish port `5000` to reach it from outside the container

Cursor CLI is installed under `/opt/cursor-agent`, with both commands on the system `PATH`, so mounting a persistent home directory does not hide it. Run `agent login` for interactive authentication, or set `CURSOR_API_KEY` for headless use; `agent status` checks authentication. This CLI is separate from the `cursor-sdk-bridge` used by the [Cursor API](#cursor-api).

## Local Run

```bash
MCP_ADDR=:8080 \
SANDBOX_ROOT=/workspace \
MCP_AUTH_TOKEN=secret-token \
go run .
```

`MCP_AUTH_TOKEN` is required — the server refuses to start without it
(see [Environment Variables](#environment-variables)).

Default endpoints:

- MCP endpoint: `http://127.0.0.1:8080/mcp`
- health: `http://127.0.0.1:8080/healthz`

## Docker Run

```bash
docker build -t butter-box .

docker run --rm -p 8080:8080 \
  -e MCP_AUTH_TOKEN=secret-token \
  -e SANDBOX_ROOT=/workspace \
  -v "$PWD:/workspace" \
  butter-box
```

## Docker Compose

Example `compose.yaml`:

```yaml
services:
  butter-box:
    image: ghcr.io/orvice/butter-box:main
    ports:
      - "8080:8080"
    environment:
      MCP_ADDR: ":8080"
      MCP_HTTP_PATH: "/mcp"
      MCP_AUTH_TOKEN: "secret-token"
      SANDBOX_ROOT: "/workspace"
      SANDBOX_SHELL: "/bin/bash"
    volumes:
      - /tmp/sandbox-workspace:/workspace
      # Persist the butterbox user's home dir: CLI auth state (e.g. gws
      # OAuth tokens), npm/pip/go user installs, shell history, etc.
      - butterbox-home:/home/butterbox
    restart: unless-stopped

volumes:
  butterbox-home:
```

Start it with:

```bash
docker compose up -d
```

## Workspace Environment File

On startup, ButterBox loads `/workspace/.env` when the file exists. It uses standard dotenv syntax, for example:

```dotenv
MCP_AUTH_TOKEN=secret-token
PI_WEB_ENABLED=true
PI_WEB_PASSWORD=long-random-password
```

Variables already present in the container environment take precedence, so Docker or Compose can still override values from the file. A missing file is ignored; an unreadable or malformed file stops startup with an error. Loaded variables configure ButterBox and are inherited by child processes such as `pi`, `pi-web`, and `cursor-sdk-bridge`. The file is read once per ButterBox start, so restart the container after changing it.

For the Compose example above, the host-side file is `/tmp/sandbox-workspace/.env`; entries supplied there can be removed from the Compose `environment` block. The workspace is accessible to ButterBox tools and agents, so treat `.env` as readable by them, keep it out of version control, and use restrictive file permissions when it contains secrets.

## Environment Variables

- `MCP_ADDR`: HTTP listen address, default `:8080`
- `MCP_HTTP_PATH`: MCP HTTP path, default `/mcp`
- `MCP_AUTH_TOKEN`: **required.** Protects the MCP endpoint and the Pi API with `Authorization: Bearer <token>` and is the default token for the Cursor API. The server refuses to start without it — there is no unauthenticated mode.
- `SANDBOX_ROOT`: workspace root for file access and command execution, default current directory
- `SANDBOX_SHELL`: shell used by the `ExecCommand` tool, default `bash`
- `MCP_STATELESS`: enable stateless streamable HTTP mode, default `false`
- `MCP_JSON_RESPONSE`: prefer `application/json` responses, default `false`
- `PI_WEB_ENABLED`: run [pi-web](https://github.com/agegr/pi-web) as a supervised child process and reverse-proxy it, default `false`
- `PI_WEB_PASSWORD`: required when `PI_WEB_ENABLED` is set; enables pi-web's built-in HTTP Basic Auth (username is always `pi`)
- `PI_WEB_PORT`: internal port pi-web listens on (loopback only), default `30141`
- `ADMIN_PASSWORD`: enables the read-only [admin status page](#admin-status-page) at `/admin/` and is its own login password. Unset or blank leaves the page closed. It is never read from, or defaulted to, `PI_WEB_PASSWORD` or `MCP_AUTH_TOKEN`
- `PI_API_ENABLED`: expose the ConnectRPC [pi session API](#pi-api) at `/butterbox.pi.v1.PiService/`, default `false`
- `PI_API_MAX_SESSIONS`: cap on concurrently active pi session processes, default `8` (the short-lived process behind a session-less `GetAvailableModels` is not counted)
- `PI_API_IDLE_TIMEOUT`: stop a session process after this much inactivity (Go duration, session file is kept and re-attached on next use), default `30m`
- `PI_BIN`: pi executable, default `pi`
- `PI_SESSION_DIR`: override pi's session storage directory (passed as `--session-dir`)
- `CURSOR_API_ENABLED`: expose the ConnectRPC Cursor session API, default `false`
- `CURSOR_API_KEY`: Cursor API key passed to `cursor-sdk-bridge`; never returned by ButterBox
- `CURSOR_AUTH_TOKEN`: optional bearer token dedicated to the Cursor API; defaults to `MCP_AUTH_TOKEN`
- `CURSOR_MAX_SESSIONS`: cap on active Cursor bridge processes, default `PI_API_MAX_SESSIONS` or `8`
- `CURSOR_API_IDLE_TIMEOUT`: stop an idle Cursor bridge while retaining agent state, default `30m`
- `CURSOR_SDK_BRIDGE_BIN`: bridge executable, default `cursor-sdk-bridge`
- `LINEAR_ENABLED`: run pi as a [Linear agent](#linear-agent), default `false`
- `LINEAR_CLIENT_ID` / `LINEAR_CLIENT_SECRET`: the Linear OAuth app's credentials; required when `LINEAR_ENABLED` is set
- `LINEAR_WEBHOOK_SECRET`: the Linear app's webhook signing secret; required when `LINEAR_ENABLED` is set
- `LINEAR_INSTALL_SECRET`: gates `/linear/install`, at least 16 characters; required when `LINEAR_ENABLED` is set
- `LINEAR_BASE_URL`: the box's public HTTPS URL, e.g. `https://box.example.com`; the OAuth callback is `<LINEAR_BASE_URL>/linear/oauth/callback`. Required when `LINEAR_ENABLED` is set
- `LINEAR_STATE_DIR`: where the Linear OAuth installations and session map are kept, default `~/.butterbox/linear`
- `LINEAR_PI_CWD`: working directory of the pi sessions Linear starts, absolute or relative to `SANDBOX_ROOT` (same rules as `CreateSession.cwd`), default `SANDBOX_ROOT`
- `LINEAR_PI_PROVIDER` / `LINEAR_PI_MODEL` / `LINEAR_PI_THINKING_LEVEL`: optional pi model settings for those sessions
- `LINEAR_RUN_TIMEOUT`: abort a Linear-triggered pi run after this long (Go duration), default `30m`

## Pi Web

When `PI_WEB_ENABLED=true`, the server launches `pi-web` bound to `127.0.0.1` and reverse-proxies it at `/` on the main listen address (`/mcp` and `/healthz` keep precedence). The child process is restarted with backoff if it exits, and pi-web's own Basic Auth protects the UI:

```bash
docker run --rm -p 8080:8080 \
  -e MCP_AUTH_TOKEN=secret-token \
  -e PI_WEB_ENABLED=true \
  -e PI_WEB_PASSWORD=long-random-password \
  butter-box
```

Then open `http://127.0.0.1:8080/` and log in with username `pi` and the configured password. Do not expose it over plain HTTP to the internet — terminate TLS in front of it.

## Pi API

When `PI_API_ENABLED=true`, ButterBox exposes the [pi coding agent](https://github.com/earendil-works/pi) as an agent runtime over ConnectRPC. The service is defined in [`proto/butterbox/pi/v1/pi.proto`](proto/butterbox/pi/v1/pi.proto) and mounted at `/butterbox.pi.v1.PiService/`, protected by the same required `MCP_AUTH_TOKEN` bearer auth as the MCP endpoint (see [Environment Variables](#environment-variables)).

Each session maps to a supervised `pi --mode rpc` child process speaking pi's JSONL RPC protocol. Session IDs are pi's own session IDs and session data lives in pi's session directory, so idle sessions are stopped and transparently re-attached on next use — and every API-driven session shows up in pi-web when that is enabled too. Extension UI dialogs are auto-cancelled so a headless run can never wedge.

`CreateSession` accepts an optional `cwd` — the working directory for the pi process, absolute or relative to `SANDBOX_ROOT`. It must resolve inside the sandbox root and exist, or the call fails with `invalid_argument`; empty keeps the server's own working directory. The effective directory is reported back on the `Session` message, and re-attached sessions are respawned in the session's recorded cwd (read back from pi's session file header when needed).

RPCs: `GetCapabilities` (Box API feature detection; no Pi process needed unless checking a supplied `session_id`), `CreateSession`, `ListSessions` (every session on the box, newest first: active processes plus inactive sessions found on disk, each flagged `active` and stamped `updated_at_unix`), `GetSession`, `ListEntries` (the session transcript — see below), `GetAvailableModels` (models pi can use, with provider, modalities, limits, and USD-per-million-token costs), `ListDirectories` (browse the sandbox root for a working-directory picker), `SendMessage` (unary, returns after the run fully settles), `SubmitMessage` + `GetTurn` (async: submit returns immediately with a turn cursor; poll or long-poll for the result — see below), `StreamMessage` (server stream of raw pi events, ends with `agent_settled`), `ListHostCalls`/`RespondHostCall` (opt-in per-turn host tools — see below), `AbortSession`, `DeleteSession` (`purge: true` also removes the session file).

`ListEntries` is what a chat client renders from: it returns the session's entries verbatim as pi JSON (`message`, `model_change`, ... — each with its entry `id`), re-attaching the session if needed. Empty `after_cursor` returns the full transcript; passing the last entry id already seen (or a `SubmitMessage` turn cursor) returns only what came after, so a refresh loop polls incrementally. The response carries the current `leaf_id` (the next natural cursor) and `running` — during an in-flight run the listing grows as entries are recorded, so a polling client sees tool activity before the turn settles. An unknown cursor fails with `invalid_argument`.

`GetAvailableModels` works with or without a session. With `session_id` set it asks that session's process (re-attaching it if idle), since a session's scoped model config may differ. With `session_id` empty it answers for the box: a short-lived `pi --mode rpc --no-session` process reads the catalog and is torn down, and the result is cached for five minutes so repeated dropdown loads cost one spawn. That transient process is outside the `PI_API_MAX_SESSIONS` accounting — it holds no session and lives for a single call — so a box at its session cap still answers catalog queries; if the transient process cannot start at all, the last known catalog is served rather than an error.

`ListDirectories` lists the immediate subdirectories of one directory for a working-directory picker: `path` empty means `SANDBOX_ROOT`, anything else must resolve inside it (same rules as `cwd` and the MCP tools) and be an existing directory, or the call fails with `invalid_argument`. One level per call, no recursion and no file contents; dot-directories are skipped unless `include_hidden` is set, symlinked directories are never reported, and a listing over 500 entries comes back with `truncated: true`. Each entry's `path` is absolute, so it feeds straight back in as the next `ListDirectories` path or as `CreateSession.cwd`.

For long runs prefer the async pair over `SendMessage`: `SubmitMessage` detaches the run from the request lifetime (a dropped connection never aborts it; `AbortSession` is the only way to cancel) and returns pi's entries cursor at submit time, which is stable across process restarts. `GetTurn` with `wait_seconds: 0` is a pure poll; `wait_seconds > 0` long-polls up to 30s. Completion is judged from the session entries after the cursor, so a box restart mid-run reports an honest "did not finish" (`running: false` with no `result`) instead of a stale previous answer. Submitting while a run is in flight returns the same busy error as `SendMessage`.

### Select a model for the next turn

`SubmitMessage` accepts optional `model_selection: {provider, model_id}`. Omit it to keep the session's current model; when present, both fields must be non-empty and are matched exactly (case-sensitive, no fuzzy matching). The provider is part of the identity, so two providers offering the same model ID are distinct. To switch back, submit the original provider/model ID. Resolving an Agent default is the caller's responsibility.

**Before sending a selection, clients must call `GetCapabilities` and require `submit_message_model_selection: true`.** An unimplemented/unknown RPC, a missing field, or `false` means unsupported: refuse the selected-model send or ask the user to upgrade the Box. Do not silently fall back to an unselected request. Older Boxes may ignore unknown protobuf fields and otherwise execute the wrong model successfully. Capability detection needs only Box authentication, not Pi credentials or a free session slot.

ButterBox attaches the original session and reserves the same run slot used by `SendMessage` and `StreamMessage` **before** calling Pi's native `set_model`. It waits for success, verifies the selected identity using `get_state`, then captures the entries cursor and submits the prompt. Busy requests never modify the model. The successful response includes `applied_model: {provider, model_id}` read from Pi, not echoed from the request. With a virtual model this identifies the selected router; the assistant entry records the physical model that answered.

Selection is validated by the live session's Pi process, not the potentially cached Box catalog. Pi handles authentication, session `model_change` records, and reasoning/thinking-level clamping. Every explicit selection invokes `set_model`, including a repeated selection of the current model, to recheck authentication; this release does not suppress duplicate `model_change` entries. No Chat thinking-level option is added. The model changes only within that session: session ID, file, cwd, history, Box defaults, and credentials remain unchanged, including after idle stop/re-attach.

Model-selection errors carry a `google.rpc.ErrorInfo` detail (domain `butterbox.pi`):

| Code | Reason | Meaning |
| --- | --- | --- |
| `invalid_argument` | `PI_MODEL_INVALID` | Incomplete selection, or Pi cannot find that exact available model |
| `unauthenticated` | `PI_MODEL_AUTH_UNAVAILABLE` | Pi reports missing model authentication |
| `failed_precondition` | `PI_MODEL_SET_FAILED` | Other `set_model` failures, or Pi did not apply the selected identity |

Pi 1.1.0 reports string errors (`Model not found: ...`, `No API key for ...`); unknown errors remain set failures rather than being guessed as busy. Providers without usable authentication may be absent from Pi's available snapshot and therefore report `PI_MODEL_INVALID`. Existing busy, not-found, capacity, and deadline codes retain their semantics. Rejected model setup sends no prompt and releases the slot; uncertain native commands follow the supervision rules below. ButterBox never creates a replacement session or automatically retries a prompt.

A `set_model` setup timeout stops waiting, but cannot cancel Pi's native command. ButterBox releases the slot and quarantines that session: all send entry points return `PI_MODEL_SET_FAILED` until the outstanding command responds or the process exits. The idle janitor also skips it, and `ListEntries.running` includes this unresolved setup. No prompt is sent for the timed-out setup. This retains the original process/ID, including a new session that Pi has not yet persisted (Pi 1.1.0 writes its session file only after the first user/assistant message). An indefinitely stalled command can therefore retain session capacity until it resolves or the process is stopped; a timeout is not proof the model remained unchanged.

A prompt acknowledgement timeout is likewise **not proof of rejection**. ButterBox retains its event subscription and run slot until Pi definitively rejects the prompt, the process exits, or the late-accepted run fully settles. Other sends remain busy throughout preflight and the run. `AbortSession` latches cancellation for the current reservation, including preflight: an early native idle acknowledgement cannot allow a late-accepted prompt to escape cancellation. Cancellation before prompt submission suppresses that prompt (without rolling back any model change). `SendMessage`/`StreamMessage` cancellation during preflight aborts after late acceptance; an unconfirmed abort retains supervision until settlement. This prevents a competing selection from changing the model of an ambiguously accepted prompt. Do not automatically retry a failed submit whose prompt may have been accepted; inspect the transcript/turn or use `AbortSession`. An outstanding native abort, including one whose RPC disconnected/timed out, blocks new sends and idle collection until its correlated response or process exit. `ListEntries.running` includes that pending control operation, preventing cancellation of an old reservation from leaking into the next one.

This is serialized setup, **not a transaction**: Pi may already have changed the model when a later setup/prompt call fails, and ButterBox does not roll it back. Accepted turns remain detached from the request, are polled through `GetTurn`, and are cancelled through `AbortSession`. The lock covers ButterBox's send entry points, not external processes/extensions independently modifying the session or its file.

```bash
# Require submitMessageModelSelection=true before sending a selection.
curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/GetCapabilities \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' -d '{}'

curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/SubmitMessage \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<id>","message":"Continue the task","model_selection":{"provider":"anthropic","model_id":"<exact-model-id>"}}'
```

### Per-turn host tools (`render_ui`)

ButterBox includes a versioned, trusted Pi extension for forwarding `render_ui` to a host such as Butter. It is **off by default** and enables only transport, not A2UI card validation, storage or frontend rendering. New and re-attached API sessions load the extension explicitly; ordinary pi-web/Linear/Send/Stream runs do not inherit authorization.

Deploy a relay-capable Box first. Before opting in, call `GetCapabilities` with `session_id` and require `host_tools_protocol_version: 1`, a matching `host_tools_contract_sha256`, and `host_tools_extension_ready: true`. Then submit `host_tools: {protocol_version: 1, contract_sha256: "<pinned contract hash>", allowed_tools: ["render_ui"], max_run_seconds: 1800}` alongside the message and optional `model_selection`. A missing/incompatible extension rejects the submission; upgrading Pi CLI alone does not connect Butter to A2UI. The bundled adapter is tested with Pi **1.2.0 and 1.3.0**.

The response includes a unique `turn_id`, independent of `turn_cursor`. Use `ListHostCalls` with `session_id`, `turn_id` and optional `wait_seconds` to read pending calls **before** settlement. Reads are non-consuming and disconnection never cancels the run. After validating/persisting a card, use `RespondHostCall` with those identities plus `call_id` and exactly one of `result_json` (a JSON object, e.g. `{\"surface_id\":\"s1\",\"revision\":1,\"status\":\"created\"}`) or `error` (an ordinary tool error that lets Pi correct its arguments). Continue polling calls until `running: false`; use the existing `GetTurn`/`ListEntries` for final text/history. **Do not wait only on `GetTurn` while a tool is awaiting its host result.**

Identical receipts are retryable, conflicting receipts are rejected, and calls cannot cross turns/sessions. Pending calls are revoked by `AbortSession`, settlement or process loss. Host-enabled runs have a bounded lifetime (default 30 minutes; maximum 24 hours); expiry stops the exact Pi process without retrying the prompt. Completed receipts are kept for up to 10 minutes/8 turns, only within the same process. Butter must deduplicate card writes and persist before acknowledging; Box does not promise cross-system exactly-once behavior.

See the [complete v1 wire contract, limits and lifecycle](docs/pi-host-tools.md) and [shared tool contract](internal/pi/hostextension/render_ui.json). Typecheck and exercise the real extension/provider/host chain locally without external models:

```bash
npm ci --prefix internal/pi/hostextension --ignore-scripts
npm run --prefix internal/pi/hostextension typecheck
BUTTERBOX_PI_SMOKE=1 go test ./internal/pi -run '^TestRealPiHostRelay' -count=1 -v
# Optional: BUTTERBOX_PI_SMOKE_BIN=/path/to/a/pinned/pi selects another runtime.
```

The CI matrix runs this deterministic relay suite on both supported Pi versions, alongside the Go contract/regression tests.

### Pi API verification

Run `go build ./...`, `buf lint`, and `go test ./...`. The RPC contract tests use a fake Pi subprocess, including gated model setup, late `set_model`/prompt responses after the real 60-second setup deadline, competing send entry points, and request disconnection/cancellation. For the installed Pi runtime (verified with **1.1.0**), run:

```bash
BUTTERBOX_PI_SMOKE=1 go test ./internal/pi -run '^TestRealPiModelSelectionSmoke$' -count=1 -v
```

This opt-in smoke test uses temporary Pi configuration/session directories and a local OpenAI-compatible endpoint, not paid APIs or existing Box data. It verifies `get_state`, `model_change`, assistant provider/model identity, reasoning-to-non-reasoning switching, unchanged global config/history, and the real idle janitor followed by re-attach (allow about one minute). It does not verify a deployment's external provider credentials; validate those separately when deploying.

ConnectRPC speaks plain JSON over HTTP POST, so curl works:

```bash
curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/CreateSession \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' \
  -d '{"name":"my-task","provider":"anthropic","cwd":"my-repo"}'

curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/SendMessage \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<id>","message":"What files are here?"}'

# Render the transcript, then poll for new entries from the last seen id.
curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/ListEntries \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<id>","after_cursor":"<last-entry-id>"}'

# Populate a model dropdown and a cwd picker before any session exists.
curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/GetAvailableModels \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' -d '{}'

curl -X POST http://127.0.0.1:8080/butterbox.pi.v1.PiService/ListDirectories \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' -d '{"path":""}'
```

pi uses its own model credentials (`~/.pi/agent` auth or provider environment variables such as `ANTHROPIC_API_KEY`); make sure they are present in the container environment or persisted home volume.

## Cursor API

When `CURSOR_API_ENABLED=true`, ButterBox exposes the ConnectRPC `butterbox.cursor.v1.CursorService` at `/butterbox.cursor.v1.CursorService/`. It uses the same bearer-auth boundary as the MCP and Pi APIs, or `CURSOR_AUTH_TOKEN` when a dedicated token is configured. The service contract is defined in [`proto/butterbox/cursor/v1/cursor.proto`](proto/butterbox/cursor/v1/cursor.proto).

The container includes the pinned `cursor-sdk-bridge` `v1.0.32` release for Linux amd64 and arm64. Each Cursor session owns one supervised bridge process. The bridge's durable state is retained under the ButterBox user's home directory when the process is stopped for idle timeout or aborted, and the next request resumes the agent by its returned `session_id`.

`CURSOR_API_KEY` is required by the Cursor bridge for model and agent operations. It is passed explicitly to bridge SDK requests as well as the bridge environment, but is never returned in an RPC response or included in logs. A missing or invalid key returns `Unauthenticated` with a `google.rpc.ErrorInfo` detail whose reason is `CURSOR_API_KEY_MISSING_OR_INVALID`, distinct from an invalid ButterBox bearer token.

The service supports `CreateSession`, `SendMessage`, `AbortSession`, and session-less `ListModels`. `SendMessage` waits for the bridge's terminal run result and returns only final assistant text. Inline image bytes and MIME types are forwarded unchanged. A failed or cancelled run, bridge crash, busy session, capacity limit, or unknown session is returned as an explicit RPC error rather than a stale answer.

Example:

```bash
curl -X POST http://127.0.0.1:8080/butterbox.cursor.v1.CursorService/CreateSession \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' \
  -d '{"name":"cursor-task","model":"composer-2","mode":"agent","cwd":"my-repo"}'

curl -X POST http://127.0.0.1:8080/butterbox.cursor.v1.CursorService/ListModels \
  -H 'Authorization: Bearer secret-token' \
  -H 'Content-Type: application/json' \
  -d '{}'
```

Regenerate the ConnectRPC code after editing a proto with `buf generate` (config in `buf.gen.yaml`, lint with `buf lint`).

## Linear Agent

When `LINEAR_ENABLED=true`, ButterBox runs pi as a [Linear agent](https://linear.app/developers/agents): people delegate an issue to the app or mention it, Linear sends an Agent Session webhook, and pi works on it in `LINEAR_PI_CWD` and replies in the Linear session. Each Linear agent session is backed by one pi session on the shared session manager, so it counts toward `PI_API_MAX_SESSIONS`, is stopped when idle and re-attached on the next message, and shows up in `ListSessions` and pi-web like any other session.

Setup:

1. In Linear, go to Settings → API → New OAuth app. Set the callback URL to `https://<your-box>/linear/oauth/callback` and the webhook URL to `https://<your-box>/linear/webhook`. Enable Agent Session events. Copy the client ID, client secret and webhook signing secret into the `LINEAR_*` variables.
2. Start the box, then open `https://<your-box>/linear/install?install_secret=<LINEAR_INSTALL_SECRET>` and approve the install. The app is installed with the `read,write,app:assignable,app:mentionable` scopes as an app actor. Its token is kept in `LINEAR_STATE_DIR` and refreshed before it expires. You can install into several workspaces: each webhook is answered with the token of the workspace it came from.
3. Assign an issue to the app or mention it in a comment.

How a session runs:

- **New session.** When a session is created, the box acknowledges it at once, since Linear marks a session unresponsive otherwise. It then starts a pi session with Linear's prompt context and posts pi's final message as the reply.
- **Progress.** Tool calls appear as progress actions, at most one every few seconds. Obvious credentials are redacted from everything posted, but that redaction is best effort.
- **Messages mid-run.** A message sent during a run is queued and delivered to the same pi session when the run settles.
- **Stop.** Linear's stop button aborts the run and drops the queue.
- **Restart.** If the box restarts mid-run, the next start tells the session the run was cut short. The pi session and its history are kept.

The three `/linear/*` routes are public: Linear and your browser have to reach them without the box bearer token. The webhook is authenticated by Linear's HMAC signature, and deliveries more than a minute old are rejected. The install route is gated by `LINEAR_INSTALL_SECRET`, and the OAuth callback by a single-use state. Expose only these routes publicly, not `/mcp` or the Pi API, and put TLS in front.

**Security.** Anyone who can mention the app in your Linear workspace can make pi run commands on the box. That means the `butterbox` user's passwordless `sudo` and every CLI credential in its home directory. Treat Linear access to the app as shell access to the box.

## Admin Status Page

`/admin/` is a small, read-only status page for this one box: which local services are reachable, which agent CLIs are installed and whether they have local credentials, and what Pi is configured to use. It is a Go-rendered page in `internal/admin/` (templates and CSS embedded in the binary, no external requests, no separate frontend) and ships in the existing image. The UI is in Simplified Chinese.

![Admin status page, 1440px](docs/screenshots/admin-desktop-1440.png)

<img src="docs/screenshots/admin-mobile-390.png" alt="Admin status page, 390px" width="260"> <img src="docs/screenshots/admin-login-error-390.png" alt="Admin login with a wrong password, 390px" width="260">

### Enabling it

Set `ADMIN_PASSWORD` (put it in `/workspace/.env` or the container environment) and restart:

```bash
docker run --rm -p 8080:8080 \
  -e MCP_AUTH_TOKEN=secret-token \
  -e ADMIN_PASSWORD=another-long-random-password \
  butter-box
```

Open `http://127.0.0.1:8080/admin/` (`/admin` redirects there). The page has its own password login and session cookie (`HttpOnly`, `SameSite=Strict`, `Secure` behind HTTPS, 12 hours, in memory). It does not share a session with Pi Web, does not accept the MCP bearer token, and never falls back to `PI_WEB_PASSWORD`; you may choose to set the same value for both, but it is configured separately. Repeated wrong passwords are rate-limited per client address. The page, the status endpoint (`GET /admin/api/status`, JSON) and the refresh endpoint all require the admin session. Terminate TLS in front of the box before exposing it.

Without `ADMIN_PASSWORD` the page and all its routes answer `404`; they are still registered, so `/admin/` is never forwarded to Pi Web. An existing deployment that serves MCP at exactly `/admin` or `/admin/` keeps working while `ADMIN_PASSWORD` is unset (no admin route is added); setting `ADMIN_PASSWORD` with such a path is refused at startup, and any other `MCP_HTTP_PATH` (including `/admin/mcp`) is fine. The root page, `/mcp`, `/healthz` and the Pi, Cursor and Linear routes behave as before.

The build version comes from `-ldflags "-X github.com/orvice/butter-box/internal/admin.BuildVersion=..."` (the Dockerfile's `BUILD_VERSION` build argument, set to the commit by the publish workflow), then from the VCS revision Go embeds, and shows `未知` when neither exists.

### What it shows

Every check is local and read-only. A check never calls a remote service, starts a session, runs a tool, installs or refreshes anything, or verifies a credential. There is no polling: it runs when the page loads and when you press 刷新状态. One check has a 15 second deadline that covers the CLI runs, the loopback request and the file reads; a check that cannot finish fails as a whole and the previous result stays on screen with a notice. Concurrent requests share one running check, no lock is held while it runs, and a request that gives up waiting does not cancel it.

**本机服务** lists Pi Web, Pi API, Box MCP, Cursor API and Linear Agent with their purpose. The state comes from this instance's effective configuration and the routes it actually registered:

| State | Meaning |
|---|---|
| 登录页可访问 | The Pi Web entry answered `2xx` with an HTML page that has a password field. |
| 跳转至登录 | The Pi Web entry redirected to a login or sign-in path on this host. The redirect is not followed, and a redirect to another host is not claimed as a login. |
| 入口响应 | The Pi Web entry answered `2xx`/`3xx` and nothing more is known about what it served. |
| 入口要求认证 | The entry is served and rejects callers without credentials (bearer token, or a webhook signature for Linear). A 401 means "protected", not "healthy". |
| 未发现入口 | This instance does not serve it, for example the Cursor API when `CURSOR_API_ENABLED` is off. It is a configuration state, not a fault. Cursor CLI can be installed while the Cursor API is off. |
| 无法判断 | A local check gave no usable answer (connection refused, timeout, 404 or 5xx from Pi Web). A 404 alone does not show a fault. |

The Pi Web checks are one bare `GET /` to `127.0.0.1:<PI_WEB_PORT>`: no credentials, no proxy, redirects not followed, at most 64 KiB of an HTML body read.

Box MCP expands to show what other agents can do on this box (**其他 Agent → 这台 Box**): the `ReadFile`, `WriteFile` and `ExecCommand` tools and the `exec_task` prompt. There is no run or test button. This is the opposite direction of the MCP servers Pi is configured to call.

**CLI 清单** covers Pi, Codex, Cursor CLI, OpenCode (Agent CLI) and `gh`, `glab`, `gog` (服务 CLI). Each is found on `PATH` and asked for its version with a fixed `--version` argument (`gog` also tries `version`) with no shell, a 5 second timeout, a minimal environment (no credentials, update checks switched off where the CLI documents it) and capped output. Only a parsed version token is kept; command output is never returned. A missing CLI shows 未安装 and `—`.

The 本机认证 column says only what is configured on this machine, never whether the remote accepts it:

| State | Meaning |
|---|---|
| 已配置 · 未验证 | A local credential exists (a credentials file or an API key variable). It has not been checked against the remote. |
| 未配置 | Every local place the CLI reads credentials from is empty or absent. Shown only when that is reliable. |
| 无法判断 | There is no reliable side-effect-free local check, the config is unreadable, or the CLI did not run (timeout or error). |

Credential files are opened only to see whether they hold an entry (a regular file under 1 MiB, never a FIFO or device); the values are not kept, shown or logged. A `{}` or pretty-printed empty file is not a credential. Positive evidence is: Pi `auth.json`, an inline `apiKey` in `models.json`, or any provider variable Pi documents (including `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_OAUTH_TOKEN`, `COPILOT_GITHUB_TOKEN`); Codex `auth.json` with an API key or tokens, or `OPENAI_API_KEY`; Cursor CLI `~/.config/cursor/auth.json` with a token, or `CURSOR_API_KEY`; OpenCode `auth.json` or provider variables; `gh` `hosts.yml` or token variables; `glab` `config.yml` token or token variables.

Absence is only reported as 未配置 where every credential location is known: Codex (no `auth.json` entry, no key variable and no `config.toml`, which can select keyring storage or a custom provider), Cursor CLI (the two mechanisms above), `gh` and `glab` (with a `glab` config that has no token, such as keyring storage, being 无法判断). Pi and OpenCode accept ambient cloud credentials, `!command` keys and far more providers than can be listed, so without positive evidence they show 无法判断. A credential file that is unreadable, malformed or of an unknown shape is also 无法判断. `gog` keeps tokens in the platform keyring, which cannot be checked without running it, so it always shows 无法判断. `PI_BIN` selects the Pi executable that is checked.

The **值得关注** counts (未安装, 认证未配置, 无法判断) are computed from this check's CLI results. The header shows the ButterBox build version, the Pi Web version (read from its installed `package.json`, or `未知`), and the time of the last check, with a **返回 Pi Web** link when Pi Web is enabled.

**Pi 工具配置** is a view of Pi's user-level configuration (`$PI_CODING_AGENT_DIR`, default `~/.pi/agent`) and is labelled "仅显示配置；未验证当前会话是否加载。" It lists the names of the MCP servers in `mcp.json` (with 禁用 for `enabled: false`) and Pi's tools from `settings.json` `defaultTools` with their configured enabled state, resolved by Pi's documented rules. It never shows MCP URLs, commands, arguments, headers, environment, keys or the raw configuration; those fields are never read. It does not start Pi, connect to an MCP server or run a tool, and it ignores project-level `.pi/` files. An empty MCP list and an unreadable file each have their own state.

The page offers no CLI upgrade, login, or MCP or service start/stop.

### Verification

`go test ./internal/admin ./internal/app` covers this feature with fixtures and fakes, with no real accounts, keys or network: closed-by-default routing and no fall-through to Pi Web, login and session behavior (wrong passwords, Pi Web credentials and the MCP token do not work), the seven CLI states, timeout/failure/unreadable paths, secret filtering for CLI output and Pi configuration, the service states (including the Pi Web evidence labels), refresh failure and hung checks keeping the last result, concurrent login attempts staying within the rate limit, and unchanged existing routes.

## MCP Server JSON Example

Example client configuration for a streamable HTTP MCP server with bearer auth:

```json
{
  "mcpServers": {
    "butter-box": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer secret-token"
      }
    }
  }
}
```

If your MCP client uses a different schema, keep the same core values:

- endpoint: `http://127.0.0.1:8080/mcp`
- auth header: `Authorization: Bearer <token>`

## Tools

### `ReadFile`

Request payload:

```json
{
  "path": "relative/or/absolute/path"
}
```

### `WriteFile`

Request payload:

```json
{
  "path": "tmp/hello.txt",
  "content": "hello world",
  "createDirs": true
}
```

### `ExecCommand`

Request payload:

```json
{
  "command": "pwd && ls -la",
  "cwd": ".",
  "timeoutSeconds": 30,
  "env": {
    "FOO": "bar"
  }
}
```

The result includes:

- `cwd`
- `exitCode`
- `stdout`
- `stderr`

## Notes

- All file paths are constrained to `SANDBOX_ROOT` to prevent path escape.
- The `ExecCommand` tool working directory is also constrained to `SANDBOX_ROOT`.
- Command output is truncated to avoid returning excessively large responses.
