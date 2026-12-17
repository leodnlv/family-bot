set dotenv-load

data_dir := env("DATA_DIR", "./data")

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

test:
    go test ./...

# vet + test
check:
    go vet ./...
    go test ./...
