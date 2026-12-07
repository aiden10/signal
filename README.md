# About

Signal AI agent and group chat bot triggered by `@gemini` or by replying to one of the bot's messages. Powered by Google Gemini (`google.golang.org/genai`) for chat, vision, Google Search grounding, agentic tool calling, message history search, persistent group memory, and local monthly budget tracking.

Allowlisted users (always including `PHONE_NUMBER`, plus anyone added via `/allow <phone>`) can have the bot run shell commands, execute code, read/write files, and fetch live data inside a managed, internet-enabled Docker sandbox container (`signal-agent-sandbox`). Non-allowlisted users still receive normal chat replies (with Google Search grounding, no container tool access).

# Structure
## main.go
Entry point. Loads `.env`, initializes the Docker sandbox runner, Gemini provider, SQLite database, allowlist, handlers, and WebSocket listener.

## llm/
- `llm/llm.go` — Gemini chat, vision, Google Search grounding (chat-only mode), persistent group memory injection, and usage tracking.
- `llm/agent.go` — Multi-step Gemini function-calling agent loop exposing `run_command`, `read_file`, `write_file`, `list_files`, `send_file`, `sandbox_status`, `search_messages`, `get_messages_around`, `read_memory`, and `update_memory`.
- `llm/pricing.go` — Token pricing table and cost calculation from Gemini `UsageMetadata`.

## sandbox/
- `sandbox/docker.go` — Managed Docker sandbox wrapper using `docker exec` against the long-lived `signal-agent-sandbox` container with timeouts, output truncation, and disk quota enforcement.
- `Dockerfile.sandbox` & `scripts/setup-sandbox.sh` — Non-root Debian container image and idempotent setup script with CPU, memory, PID, and `/tmp` limits plus persistent `/workspace` volume.

## handlers/
- `handlers/events.go` — Routes incoming messages, ignores the bot's own synced echoes, gates sandbox tools by allowlist, and runs LLM/agent requests asynchronously per chat.
- `handlers/commands.go` — Parses and handles `/command` messages before embedding or LLM calls.
- `handlers/allowlist.go` — Phone number normalization (e.g. `6475551234` -> `+16475551234`) and admin/allowlist checks.
- `handlers/history.go` — Stores messages in SQLite, manages per-group persistent memory, agent logs, bot timestamps, attachments, and monthly API budget reports.
- `handlers/settings.go` — Per-chat context limits and system prompt settings.
- `handlers/images.go` — Fetches image attachments from the Signal API for Gemini vision.
- `handlers/socket.go` — WebSocket connection loop to `signal-cli-rest-api`.

## models/
- `models/events.go` — Signal envelope models, quotes, attachments, and sender number extraction.
- `models/client.go` — HTTP client for sending Signal messages and fetching attachments.

## db/db.go
SQLite persistence (`memory.db`) for chat messages, persistent group memory (`group_memory`), per-chat settings, bot timestamps, message attachments, `allowed_users`, `agent_logs`, and `api_usage`.

## testing/
Integration tests against a remote Signal API over an SSH tunnel:
- `go test ./testing/... -v -run TestGenerateEmbedding`
- `go test ./testing/... -v -run TestMessageRequiringSearch`
- `go test ./testing/... -v -run TestHandleDataMessage`

Offline unit tests:
- `go test ./handlers ./llm ./models ./sandbox`

# Running
First set up [signal-cli-rest-api](https://github.com/bbernhard/signal-cli-rest-api) in `json-rpc` mode.

Copy `.env.example` to `.env` and fill in the required values:

```
SERVER_URL=http://localhost:8080
SOCKET_URL=ws://localhost:8080/v1/receive/{phone_number}
GROUP_ID=the regular "id" of the target chat (from /v1/groups/{phone_number})
PHONE_NUMBER=+11234567
GEMINI_API_KEY=your_gemini_api_key
```

Optional overrides (all have sensible defaults):
- `GEMINI_MODEL` (default `gemini-4-hydrogen`)
- `GEMINI_THINKING_LEVEL` (default `low`; supports `low`, `medium`, `high`, `xhigh`, `off`)
- `MONTHLY_BUDGET_USD` (default `10.0`)
- `AGENT_MAX_STEPS` (default `12`)
- `SANDBOX_ENABLED` (default `true`)
- `SANDBOX_MEMORY` (default `1g`), `SANDBOX_CPUS` (default `1.0`), `SANDBOX_PIDS_LIMIT` (default `256`), `SANDBOX_MAX_DISK_MB` (default `2048`)

To start the sandbox container locally, run `bash scripts/setup-sandbox.sh`, then `go run .`.

# Deployment (Zero-SSH CI/CD)
Pushes to `main` trigger `.github/workflows/deploy.yml`:
1. Runs offline unit tests in GitHub Actions.
2. Connects to the server over SSH and pulls `main`.
3. Automatically builds `Dockerfile.sandbox` and creates/updates the managed `signal-agent-sandbox` container with resource limits (1 GB RAM, 1 CPU core, 256 PIDs, 256 MB `/tmp`, persistent `signal-agent-workspace` volume, outbound internet access).
4. Builds `signal-bot`, restarts the `signal-bot` tmux session, and rolls back on failure.

No manual SSH configuration or `.env` changes are needed if `GEMINI_API_KEY` and `PHONE_NUMBER` are already configured on the server.

# Commands
- `/history <n>` — recent messages sent to the AI (default 20, max 200)
- `/system-prompt <prompt>` — set or view the per-chat system prompt
- `/memory [add <fact> | clear]` — view or edit the persistent group memory file (survives `/sandbox-reset`)
- `/budget [limit <usd> | set-spent <usd>]` — view estimated monthly Gemini API spend & remaining budget (default `$10.00`, tracked locally from API usage metadata)
- `/settings` — show the current chat settings
- `/reset` — restore default chat settings
- `/allow <phone>` — allow a phone number to use agent sandbox tools (admin only; accepts local formats like `6475551234` or E.164 `+16475551234`)
- `/disallow <phone>` — remove a phone number from agent tools (admin only; cannot remove `PHONE_NUMBER`)
- `/allowed` — list phone numbers on the agent allowlist
- `/sandbox` — check sandbox container status and disk/CPU/memory limits (allowlisted users)
- `/sandbox-reset` — wipe files in the sandbox workspace (admin only)
- `/agent-log [1-5]` — show recent agent thoughts, tool calls, and results directly in Signal (allowlisted users; also streamed live to `docker logs -f signal-agent-sandbox` and `signal-bot.log`)
- `/help` — list available commands
- `/ping` — check whether the bot is online
