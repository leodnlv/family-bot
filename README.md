# family-bot

A Telegram family assistant that runs in a private group with Topics. It keeps lists such as birthdays and sends reminders. It's built on Claude through [pi](https://pi.dev). See `AGENTS.md` for the design and code layout.

The full documentation is at **[family-bot.leodnlv.com](https://family-bot.leodnlv.com)**. Its source is in [`docs/`](docs/src/content/docs/); run it locally with [Bun](https://bun.sh): `just docs` (dev server at http://localhost:4321) or `just docs-build` (static build in `docs/dist`).

## Prerequisites

- Go (the version in `go.mod`): `brew install go`
- [just](https://github.com/casey/just): `brew install just`. Run `just` to list the recipes. They load `.env` automatically.
- `pi` on `PATH`
- A Claude account for pi to log in with
- For voice messages (optional): `brew install whisper-cpp ffmpeg`

## 1. Telegram setup

1. Create a bot with [@BotFather](https://t.me/BotFather) (`/newbot`) and copy the token.
2. In BotFather, run `/setprivacy`, pick your bot, and choose **Disable**. This lets the bot see every message in the group.
3. Create a group, open its settings, and turn on **Topics**. That makes it a forum supergroup.
4. Add the bot to the group and make it an **admin** with **Manage Topics** and **Pin Messages**.

## 2. Configure

```fish
cp .env.example .env
```

Set `TELEGRAM_BOT_TOKEN` in `.env`. Leave `CHAT_ID` and `USERS` empty for now.

## 3. Find the chat and user IDs

```fish
just dev
```

With `CHAT_ID` or `USERS` empty, the bot runs in **discovery mode**. Each person sends a message in the group, and the bot logs `chat_id` and `user_id` for every message. Stop it with Ctrl+C and fill in `.env`:

```
CHAT_ID=-100xxxxxxxxxx
USERS=111111111:Alice,222222222:Bob
```

## 4. Log pi in

The bot runs pi with its own config dir, `./data/pi-agent`, so pi has to be logged in there. Your normal `~/.pi` login isn't used.

```fish
just login
```

In pi, run `/login`, pick Anthropic, finish the login, and then quit.

## 5. Run

```fish
just dev      # run from source
just debug    # the same, with debug logs
just run      # build ./familybot and run it
```

Try it: in the General topic, type `/newdir birthdays`, or just say "let's track birthdays".

### Persona (optional)

The bot's name, personality and reply language come from `PERSONA_FILE` (default `data/persona.md`), a plain-text file appended to the system prompt. Without it, the bot uses a neutral default persona and replies in whatever language you write in. Start from the example:

```fish
cp persona.example.md data/persona.md
```

The bot reads the file each time a topic's worker starts. Edits apply after a worker has sat idle for 15 minutes, or after `/reset` in that topic.

### Voice messages (optional)

Voice messages, video notes, and audio files are transcribed by a local [whisper.cpp](https://github.com/ggml-org/whisper.cpp) server, which uses ffmpeg to convert Telegram's audio. Run it in a second terminal next to the bot:

```fish
just whisper         # whisper-server on 127.0.0.1:8080, language auto-detect
                     # first run downloads large-v3-turbo q5_0 (~550 MB) to data/whisper/
just whisper-model   # download (or re-download) the model without starting the server
```

Then set `WHISPER_URL=http://127.0.0.1:8080` in `.env`. Without it, the bot answers voice messages with a "not enabled" note.

### Backups

While the bot runs, it writes a snapshot of `familybot.db` to `BACKUP_DIR` once a night (after 03:00). If the machine was asleep or off, it catches up as soon as the bot is running again. It keeps the newest `BACKUP_KEEP` files, named `familybot-YYYY-MM-DD-HHMMSS.db`. Put `BACKUP_DIR` on iCloud Drive or another disk so the backups survive losing this machine:

```fish
just backup   # take one now, e.g. before a risky change; safe while the bot is running
```

To restore, stop the bot, delete `data/familybot.db-wal` and `data/familybot.db-shm`, and copy a backup over `data/familybot.db`. Only the database is backed up: `.env` and the pi login (`just login`) need to be set up again.

Commands: `/newdir`, `/dirs`, `/reminders`, `/pause`, `/resume`, `/pause_all`, `/resume_all`, `/reset`.

## Optional settings

These go in `.env`. Defaults are in `.env.example`.

| Var | Default | |
|---|---|---|
| `DATA_DIR` | `./data` | SQLite DB, pi config, and sessions |
| `PI_BIN` | `pi` | Path to the pi binary |
| `PI_MODEL` | `anthropic/claude-sonnet-5-5` | Model the agent uses |
| `PI_THINKING` | `low` | Thinking level |
| `TIMEZONE` | `Europe/Amsterdam` | Used for reminders and dates |
| `TOOLS_ADDR` | `127.0.0.1:8765` | Local MCP tool server |
| `DEBUG` | | Set to anything for debug logs |
| `WHISPER_URL` | | whisper-server base URL. Empty means voice is off |
| `WHISPER_MODEL` | `./data/whisper/ggml-large-v3-turbo-q5_0.bin` | Model for `just whisper` / `just whisper-model` |
| `WHISPER_PORT` | `8080` | Port for `just whisper` |
| `BACKUP_DIR` | `./data/backups` | Where nightly and `just backup` DB snapshots go |
| `BACKUP_KEEP` | `14` | How many snapshots to keep; older ones are deleted |

## Development

```fish
just test
just check    # vet + test
```

The tests need no Telegram connection and no pi.

Docker support is planned but not added yet (see Status in `AGENTS.md`).
