# family-bot — Implementation Plan

A Telegram family assistant for two people. It is a Go service that runs pi (pi.dev) in RPC mode with Claude, and it stores a structured knowledge base in SQLite. The whole thing runs in Docker.

## 1. Decided UX

| Area | Decision |
|---|---|
| Client | One private Telegram **supergroup with Topics enabled** |
| Topics | **General** is the free-form chat. Each knowledge directory gets its **own topic**, which the bot creates |
| Who can use it | Only two allowlisted Telegram user IDs. Everyone and everything else is ignored silently |
| Reply behavior | Replies automatically, with no @mention needed. The agent may choose to stay silent (see §5.4) |
| Pausing | `/pause` and `/resume` stop and restart **replies** in the current topic. `/pause_all` and `/resume_all` do it everywhere. Reminders keep firing either way |
| Identity | Every message is tagged with the sender. Each person has stored preferences |
| Directories | Can be created by command (`/newdir birthdays`) or by plain talk ("start tracking birthdays"). The bot **proposes a template** and posts Confirm / Edit buttons |
| Entries | Added, edited, and queried in natural language from **any** topic, including General. General can write to any directory |
| Forms | The agent can ask questions with inline buttons when it needs input |
| Deleting | Either person can delete entries or whole directories. **Every delete needs a button confirmation, and the Go code enforces it**, not the LLM |
| Proactive | Reminder rules defined per template (e.g. birthdays: 3 days before, and on the day) plus one-off reminders ("remind me Friday to call mom"). Timezone `Europe/Amsterdam`, no quiet hours |
| Language | Understands Russian and English. Replies in English by default |
| Media | Photos are passed to Claude as images, read once, and then discarded. Small text documents are put inline. Voice is out of scope |
| Web access | Out of scope for now. It will be added later as pi plugins |
| Hosting | Docker on the home Mac mini, using long polling so no public URL is needed. Can move to a VPS later |

## 2. Architecture

```
┌──────────────────────── docker container ─────────────────────────┐
│                                                                   │
│  familybot (Go)                                                   │
│  ├─ telegram   long-poll, allowlist, commands, callbacks, pins    │
│  ├─ router     topic → pi worker, pause state, message formatting │
│  ├─ agent      pi process manager + RPC (JSONL over stdio)        │
│  ├─ tools      MCP server on 127.0.0.1, agent tools               │
│  ├─ kb         SQLite store, templates, validation, rendering     │
│  └─ scheduler  reminders (rules + ad hoc), Europe/Amsterdam       │
│        │ stdio                    ▲ HTTP (localhost + token)       │
│        ▼                          │                               │
│  pi --mode rpc  (one per active topic)                            │
│  └─ built-in MCP client → tools (bearer token per process)        │
│                                                                   │
│  /data (volume): familybot.db, pi sessions, pi agent dir          │
└───────────────────────────────────────────────────────────────────┘
```

### 2.1 Tool bridge: MCP
Go serves the agent's tools over **MCP (streamable HTTP on 127.0.0.1)**. Pi's built-in MCP client connects to it, so there's no TypeScript. Go writes `<agent-dir>/mcp.json` at startup:
```json
{"mcpServers": {"familybot": {
  "url": "http://127.0.0.1:8765",
  "headers": {"Authorization": "Bearer ${FAMILYBOT_TOKEN}"},
  "exposure": "direct"}}}
```
Each pi process gets its own `FAMILYBOT_TOKEN` env var, and pi expands it into the header. That tells Go which topic and which triggering user every tool call belongs to. `exposure: direct` declares the tools to the model like built-ins, and `--tools 'mcp__familybot__*'` keeps everything else off.

### 2.2 Pi invocation (locked down)
```
pi --mode rpc \
   --model anthropic/<model> --thinking low \
   --tools 'mcp__familybot__*' --no-extensions \
   --no-context-files --no-approve \
   --agent-dir /data/pi-agent --session-dir /data/pi-agent/sessions \
   --session-id topic-<thread>-<generation> \
   --system-prompt <rendered text>
```
- Working directory: an empty directory. No bash, read, write, or edit tools. The only filesystem the agent can reach is what Go exposes through tools.
- Auth: the Claude subscription account, logged in through pi (OAuth). The credentials live in `/data/pi-agent/auth.json`, which is writable so refreshed tokens are saved. Do the login **inside the container** (`docker compose run --rm -it familybot pi`, then `/login`) instead of copying the Mac's `auth.json`. If the host and the container share one refresh token, a refresh on one side may sign the other out.
- Model: a fast Sonnet-class model with low thinking. The model is configurable.

## 3. Conversation model

- **One pi session for each topic**, stored as a session file under `/data/pi-agent/sessions/`. Pi's auto-compaction keeps context bounded. The knowledge base stays the source of truth, and the session only provides conversational continuity ("make that the 15th").
- **Warm workers.** A pi process is started on the first message in a topic and killed after 15 minutes idle. It resumes with `--session <file>`. This avoids Node startup cost on every message.
- **Serialized per topic, parallel across topics.** If a message arrives while the agent is running, it's sent with `streamingBehavior: "followUp"`.
- **Message envelope.** Each prompt is wrapped like this:
  ```
  [from: Leonid | topic: 🎂 Birthdays | 2026-12-03 17:04 Europe/Amsterdam | reply_to: <quoted text if any>]
  <message text>
  ```
- **Per-person preferences** live in SQLite and are added to the system prompt when the worker starts. The agent can update them with a tool ("remember I prefer metric units").
- **Messages sent while paused** are buffered (the last N) and included as context in the next prompt after `/resume`.

## 4. Data model (SQLite, `modernc.org/sqlite`, no cgo)

Loose normalization. Entry fields live in a JSON column, which is validated against the directory's template.

```sql
people        (tg_user_id PK, display_name, preferences TEXT)
topics        (thread_id PK, kind 'general'|'directory', directory_id NULL,
               paused BOOL, session_file TEXT)
directories   (id PK, slug UNIQUE, title, emoji, thread_id, template JSON,
               summary_msg_id, created_by, created_at, deleted_at)
entries       (id PK, directory_id FK, data JSON, created_by, updated_by,
               created_at, updated_at, deleted_at)
reminders     (id PK, text, thread_id, anchor_at, next_at, recurrence, seq,
               created_by, done_at)          -- ad-hoc only
reminder_log  (key PK, fired_at)             -- dedupe for rule reminders
pending       (id PK, kind 'confirm_delete'|'confirm_template'|'question',
               payload JSON, chat_msg_id, thread_id, expires_at)
settings      (key PK, value)   -- e.g. global pause
```

### 4.1 Template format
```json
{
  "fields": [
    {"name": "name",  "type": "text", "required": true},
    {"name": "date",  "type": "annual_date", "required": true},
    {"name": "notes", "type": "text"}
  ],
  "summary": {
    "sort": "next_occurrence:date",
    "line": "{{.name}} — {{date .date}}{{if .notes}} · {{.notes}}{{end}}"
  },
  "reminders": [
    {"field": "date", "days_before": [3, 0], "at": "09:00",
     "text": "🎂 {{.name}}'s birthday {{when}}"}
  ]
}
```
Field types for v1: `text`, `number`, `bool`, `date`, `annual_date` (month and day, year optional), `enum`, `list<text>`.

## 5. Behaviors

### 5.1 Directory lifecycle
1. The user runs `/newdir birthdays` or says "let's track birthdays".
2. The agent calls `kb_propose_directory(slug, title, emoji, template)`.
3. Go posts a readable preview of the template with **[Create] [Edit] [Cancel]** buttons.
4. On **Create**, Go creates the forum topic, inserts the directory, and posts and pins an empty summary.
5. **Edit** feeds the request back to the agent ("what would you like to change?").

### 5.2 Pinned summary
Every directory topic has one pinned message. Go renders it **deterministically** from the template's `summary` config and edits it after every change. No LLM is involved, so it's fast, cheap, and consistent. When a summary gets past Telegram's 4096-character limit, it's split across continuation messages.

### 5.3 Agent tools (served by Go)
| Tool | Notes |
|---|---|
| `kb_list_directories` | slugs, titles, templates, counts |
| `kb_search(directory, query?, filter?)` | text match plus simple field filters |
| `kb_upsert_entry(directory, id?, data)` | validated against the template. Go confirms in the chat and refreshes the summary |
| `kb_delete_entry(id)` / `kb_delete_directory(slug)` | **only creates a pending confirmation.** Go performs the delete when the button is pressed |
| `kb_propose_directory` / `kb_propose_template_change` | confirmation buttons, as in §5.1 |
| `ask_user(question, options[])` | inline buttons. **Doesn't block.** The press arrives later as a new message: `[button: "Yes" pressed by Leonid]` |
| `reminder_create(text, at, repeat?)` / `reminder_list` / `reminder_cancel` | ad-hoc reminders; the list also shows upcoming rule reminders |
| `person_set_preference(key, value)` | for the triggering person only |

Replies: the agent's final assistant text is sent to the topic. If the final text is exactly `NO_REPLY`, nothing is sent. The system prompt tells the agent to use it when y'all are talking to each other and not to the bot.

### 5.4 Reminders
- A scheduler checks every 30 seconds, in `Europe/Amsterdam` time.
- **Rule reminders** are computed on the fly from each entry's date field and its directory template's rules. No reminder rows are stored. A `reminder_log` table keyed by `(directory, entry, rule, offset, occurrence date)` makes each one fire once, and editing a date needs no bookkeeping. Rule reminders post only in their directory's topic.
- **Ad-hoc reminders** (`reminder_create`) are stored in a `reminders` table with an optional repeat: daily, weekly, monthly or yearly. They post in the topic where they were created. Repeats keep the same clock time across DST, and monthly ones clamp to month ends (Jan 31 → Feb 28 → Mar 31). Cancelling one doesn't need a confirmation.
- The reminder text is a template render, with no LLM, so reminders are cheap and reliable.
- Pausing doesn't affect reminders. A reminder up to 24 hours late (after downtime) is still sent; older ones are skipped, never replayed.
- `/reminders` lists everything due in the next 30 days.

### 5.5 Telegram details
- Library: `github.com/go-telegram/bot`. It supports forum topics, callbacks, and pins.
- The bot must be a **group admin** with *Manage Topics* and *Pin Messages*, and privacy mode must be off so it sees all messages.
- Every update is checked against the configured `CHAT_ID` and the two user IDs. Anything else is dropped.
- A `typing` chat action is sent every 4 seconds while the agent runs.
- Long messages are split. Formatting is Telegram HTML, with the system prompt asking for a small safe subset and a fallback to plain text if parsing fails.
- Commands: `/pause`, `/resume`, `/pause_all`, `/resume_all`, `/newdir <name>`, `/dirs`, `/reminders`, `/reset` (starts a fresh pi session for the topic).

## 6. Repo layout
```
cmd/familybot/main.go
internal/config/       env parsing
internal/telegram/     bot wiring, handlers, rendering helpers
internal/router/       topic routing, pause, envelopes, buffering
internal/agent/        pi RPC client + worker manager
internal/tools/        MCP tool server + tool implementations
internal/kb/           store, migrations, templates, validation, summary render
internal/scheduler/    reminder engine
internal/prompt/       system prompt (embedded) + message envelopes
Dockerfile
docker-compose.yml
```

## 7. Docker
- Multi-stage build. Stage 1 is `golang` and builds a static binary. Stage 2 is `node:22-slim` (pi needs Node ≥ 22.19), with a pinned version of `@earendil-works/pi-coding-agent` installed via `npm i -g --ignore-scripts`.
- Runs as non-root with a read-only root filesystem. The only writable path is `/data` (a volume).
- Env vars: `TELEGRAM_BOT_TOKEN`, `CHAT_ID`, `USERS=<id>:<name>,<id>:<name>`, `TZ=Europe/Amsterdam`, `PI_MODEL`.
- `restart: unless-stopped`. A nightly SQLite backup (`VACUUM INTO`) writes to `/data/backups` and keeps 14 copies.

## 8. Phases

0. **Spike.** Verify pi RPC in the container: MCP tool calls, `--session-id` resume, image prompts, and auto-compaction. Verify that the bot can create topics and pin messages, and sees every group message.
1. **Skeleton.** Config, Telegram long polling, the allowlist, the Docker image, and an echo reply in the right topic.
2. **Agent loop.** RPC client, worker manager, envelopes, the typing indicator, `NO_REPLY`, pause commands, `/reset`, and per-person preferences.
3. **Knowledge base.** Schema and migrations, templates and validation, KB tools, directory creation and topics, and pinned summaries.
4. **Interactions.** `ask_user` buttons, delete and template confirmations, and expiry of pending actions.
5. **Reminders.** Template rules, ad-hoc reminders, the scheduler, and startup catch-up.
6. **Media.** Photos passed to pi as images, and text documents inlined with a size cap.
7. **Hardening.** Structured logs, backups, graceful shutdown (drain workers), and tests (template validation, next-occurrence math across DST and Feb 29, and the router with a fake pi).

## 9. Open questions (with defaults I'll use unless told otherwise)
1. **Reply language.** Default: always English, even when the message is in Russian. Alternative: mirror the sender's language.
2. **Default reminder time.** Default: 09:00. Can be set per template.
3. **Model.** Default: the latest Sonnet with low thinking, for speed. Opus would be smarter, but slower and pricier.
4. **Pinned summary for General.** Default: none. An optional "upcoming this week" digest could be pinned there.
