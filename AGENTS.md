# family-bot

A Telegram assistant for a two-person family. It runs in one private supergroup that has Topics turned on. The bot keeps a structured knowledge base, called "directories", for things like birthdays. Each directory gets its own topic with a pinned summary. The bot also sends reminders and chats in natural language. Its name, personality and reply language come from a per-family persona file.

How it works: a Go service runs `pi --mode rpc` worker processes (Claude) and gives them tools over MCP. It stores everything in SQLite. It is meant to run in Docker on a home Mac mini, using long polling.

The code is the source of truth for behavior. This file covers the architecture, conventions, and what's left to build.

## Architecture

```
Telegram ──long poll──▶ telegram.Bot ──▶ agent.Pool ──stdio JSONL──▶ pi --mode rpc (one per topic)
                            │                                             │
                            │                          MCP over HTTP (bearer token per process)
                            ▼                                             ▼
                      kb.Service ◀──────────────────────────────── tools.Server (127.0.0.1:8765)
                      reminders.Scheduler                                 │
                            └──────────────▶ store (SQLite) ◀─────────────┘
```

- **One pi worker per topic.** A worker starts on the first message and is killed after 15 minutes idle. Messages in the same topic run one at a time, and different topics run in parallel. Sessions resume by `--session-id topic-<thread>-<gen>`. `/reset` bumps `gen`, which starts a fresh session.
- **Pi is locked down.** It runs with `--tools 'mcp__familybot__*'`, `--no-extensions` (only `builtin:mcp`), and `--no-context-files`, inside an empty work dir. The agent can't touch the filesystem. It acts only through the Go tools.
- **Tool bridge.** At startup, Go writes `<data>/pi-agent/mcp.json`. Each pi process gets its own `FAMILYBOT_TOKEN`, which tells Go which topic and which user a tool call belongs to.
- **Go code enforces safety, not the LLM.** Deletes, new directories, and template changes only create a `pending` row with confirmation buttons. Go does the actual change when someone presses the button.
- **No LLM in deterministic output.** Pinned summaries and reminder texts are rendered from Go templates.
- **Voice.** `telegram` downloads voice messages, video notes and audio files, sends them to `transcribe` (whisper-server at `WHISPER_URL`), and passes the transcript to the agent with a `voice, transcribed` header flag. This runs on the update handler, so other updates wait while a clip is transcribed. Transcripts are cached in memory (last 200) so replies to a voice message get its text in `reply_to`.
- **Backups.** `backup.Backuper` runs next to the reminder scheduler. It checks every 10 minutes and takes a snapshot when the newest one in `BACKUP_DIR` is older than the last 03:00. It counts iCloud's `.<name>.icloud` placeholders as backups. `familybot backup` takes one snapshot and exits.
- **Prompt = rules + persona.** `system.md` holds behavior that's the same for every family. The family's `PERSONA_FILE` (default `<data>/persona.md`, example in `persona.example.md`) is appended as the "Family customization" section. It's re-read whenever a worker starts.
- **Silence.** If the agent's final text is exactly `NO_REPLY`, nothing is posted.

## Layout

```
cmd/familybot/main.go    wiring: config → store → telegram → agent pool → kb/reminders → MCP server → bot start
                         also discovery mode (no CHAT_ID/USERS: only logs chat and user IDs)
internal/config/         env parsing (USERS="id:name,id:name")
internal/telegram/       updates, allowlist, commands, buttons, pins, typing indicator, paused-message buffer,
                         message splitting. Implements kb.UI, agent.Hooks and reminders.Sender
internal/agent/          rpc.go: one pi process (JSONL RPC). pool.go: per-topic workers, idle reaping, caller tokens
internal/tools/          MCP server: tool definitions → kb / reminders / store, and writes mcp.json
internal/kb/             templates (field types, validation, normalization), annual dates, summary rendering,
                         Service (directory lifecycle, entries, pending confirmations, button handling)
internal/reminders/      scheduler: template rule reminders (deduped via reminder_log) and ad-hoc reminders with repeats
internal/store/          SQLite (modernc, no cgo). Migrations live in the ordered `migrations` slice in store.go
internal/backup/         nightly `VACUUM INTO` snapshots to BACKUP_DIR with catch-up after sleep, and pruning to BACKUP_KEEP
internal/transcribe/     HTTP client for a local whisper.cpp server (`whisper-server --convert`, ffmpeg does the decoding)
internal/prompt/         system.md (embedded generic system prompt template), persona.md (default persona),
                         PERSONA_FILE loading, and message envelopes
docs/                    user documentation site (Astro Starlight + Lucode theme, run with bun); one MDX page per topic in
                         src/content/docs/, sidebar in astro.config.ts. Deployed to GitHub Pages at family-bot.leodnlv.com
                         by .github/workflows/docs.yml on pushes to main that touch docs/
```

Routing (topics, pause, envelopes, buffering) lives in `telegram/`. The scheduler lives in `reminders/`.

## Working with it

Requirements: Go (the version is in `go.mod`), `just`, and `pi` on `PATH` (or set `PI_BIN`) with a Claude login. The step-by-step setup is in `README.md`.

```fish
cp .env.example .env   # fill in TELEGRAM_BOT_TOKEN; leave CHAT_ID/USERS empty to discover IDs first
just login             # log pi in to the bot's agent dir (data/pi-agent)
just dev               # go run; `just debug` for debug logs, `just run` for the built binary
just check             # go vet + go test
just backup            # snapshot the DB to BACKUP_DIR now (`familybot backup`)
just whisper           # run the transcription server for voice messages (set WHISPER_URL); fetches the model if missing
just whisper-model     # download the whisper model only (needs `brew install whisper-cpp ffmpeg`)
just docs              # docs site dev server (needs bun)
just docs-build        # build the docs site into docs/dist
```

The `justfile` loads `.env` automatically (`set dotenv-load`). Use its recipes rather than plain `go run`, which doesn't read `.env`.

- Config is read only from env vars (see `.env.example`). Runtime data goes to `DATA_DIR` (default `./data`): `familybot.db`, `pi-agent/` (auth, mcp.json, sessions), and `workspace/`. Both `data/` and `.env` are gitignored.
- The bot must be a group admin with *Manage Topics* and *Pin Messages*, and its privacy mode must be off.
- Tests don't need Telegram or pi. They use `t.TempDir()` SQLite databases, fake `UI`/`Sender` implementations, and `httptest` for the MCP server. Keep new tests that way.

## Conventions

- **Schema changes:** add a new string to the end of `migrations` in `internal/store/store.go`. Never edit migrations that have already shipped.
- **New agent tools:** register them in `internal/tools/server.go` and put the logic in `kb`/`reminders`/`store`, not in the tool handler. Then document them in `internal/prompt/system.md` (never in a persona file), because the model only knows what the prompt tells it.
- **Destructive or structural actions** must go through a `pending` confirmation (`kb.Service.propose`). Never let a tool call apply them directly.
- **Time:** use the configured `Location` (default `Europe/Amsterdam`) everywhere. Don't use `time.Local`. Date math has to work across DST and Feb 29, and there are tests for both.
- **Telegram output** is HTML. Escape user data. Long messages are split by `telegram`'s splitter (4096-char limit).

## Status

Done: the skeleton, the agent loop, the knowledge base with confirmations, `ask_user`, reminders, voice transcription, and nightly DB backups.

Not done yet:
- Media: no photo or document handling in `telegram/`. The idea is to pass photos to pi as images (`agent.Image` exists but nothing uses it) and to inline text documents with a size cap.
- Expiry of pending actions: `pending` has no `expires_at`.
- Docker: no `Dockerfile` or `docker-compose.yml`. The plan was a multi-stage build (static Go binary, then `node:22-slim` with a pinned `@earendil-works/pi-coding-agent`), running as non-root with a read-only root filesystem, `/data` as the only writable volume, and `restart: unless-stopped`. `BACKUP_DIR` must be mounted from the host, or backups stay inside the container.
- Tests: no router test with a fake pi.

## Keeping this file up to date

The user-facing docs live in `docs/`. When a change alters behavior users or operators can see (commands, env vars, tools, templates, reminders, setup), update the matching pages in `docs/src/content/docs/` in the same change, and `README.md` if it touches setup. A new page must be added to the `sidebar` in `docs/astro.config.ts`, and `just docs-build` must pass. Internal refactors and test-only changes don't need doc updates.

Update this file in the same change whenever you:
- add, rename, or remove a package, or change who owns a responsibility (the Layout and Architecture sections)
- add an env var, a command, or a tool, or change how to build, run, or test (Working with it)
- finish or start a piece of work listed in Status
- add a convention that future changes must follow (Conventions)

Keep it short. Detail belongs in the code.
