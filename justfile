set dotenv-load

data_dir := env("DATA_DIR", "./data")
whisper_model := env("WHISPER_MODEL", data_dir / "whisper/ggml-large-v3-turbo-q5_0.bin")
whisper_port := env("WHISPER_PORT", "8080")

[private]
default:
    @just --list

# Run the bot from source (discovery mode while CHAT_ID/USERS are empty)
dev:
    go run ./cmd/familybot

# Run with debug logging
debug:
    DEBUG=1 go run ./cmd/familybot

# Build the binary to ./familybot
build:
    go build -o familybot ./cmd/familybot

# Build and run the binary
run: build
    ./familybot

# Log pi in to the bot's own agent dir
login:
    pi --agent-dir {{data_dir}}/pi-agent

# Download the whisper model (WHISPER_MODEL, default large-v3-turbo q5_0, ~550 MB)
whisper-model:
    mkdir -p "$(dirname {{whisper_model}})"
    curl -fL --progress-bar -o {{whisper_model}}.part https://huggingface.co/ggerganov/whisper.cpp/resolve/main/$(basename {{whisper_model}})
    mv {{whisper_model}}.part {{whisper_model}}

# Run the local transcription server (whisper-cpp + ffmpeg); downloads the model first if missing
whisper:
    @test -f "{{whisper_model}}" || {{just_executable()}} whisper-model
    whisper-server --model {{whisper_model}} --host 127.0.0.1 --port {{whisper_port}} --language auto --convert --no-timestamps

# Back up the database to BACKUP_DIR now (safe while the bot is running)
backup:
    go run ./cmd/familybot backup

test:
    go test ./...

# vet + test
check:
    go vet ./...
    go test ./...

# Run the documentation site locally (bun, http://localhost:4321)
docs:
    cd docs && bun install && bun run dev

# Build the documentation site into docs/dist
docs-build:
    cd docs && bun install && bun run build
