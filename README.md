# concord-go

A Go implementation of the **Concord Protocol** (CORD-01..09) over Nostr.
Concord is an end-to-end encrypted, relay-based community protocol: communities,
channels, roles, invites, epoch rekeying, disappearing messages, media, and
audio/video calls.

This repository contains the reusable engine (`client` and `pkg/...`) plus a
command-line client, a blind SFU token broker, and a headless AV bot.

## Installation

Requires Go 1.26 or newer.

```sh
go get github.com/nosuta/concord-go
```

The engine performs no I/O itself: frontends pass structs and channels, and
long-running work takes a `context.Context`. `client.Client` is the entry point.

## Components

- **`client`** — engine facade: sessions, event bus, community/admin/DM APIs.
- **`pkg/community`** — community state, channels, roles, permissions, rekeying.
- **`pkg/store`** — persistence boundary, with in-memory and pure-Go SQLite stores.
- **`pkg/voice`** — CORD-07 call keys, grants, presence, and media framing.
- **`cmd/concord-cli`** — command-line frontend; see its
  [README](cmd/concord-cli/README.md).
- **`cmd/concord-broker`** — blind CORD-07 SFU token broker.
- **`av`** — separate Go module with a headless CORD-07 bot.

Other packages implement invites, join requests, gift wrapping, DMs,
disappearing messages, pins, typing indicators, and wire-format helpers.

## Build and test

```sh
go build ./...
go test -race ./...

cd av && go build ./... && go test ./...
```

Build the CLI:

```sh
go build -o concord-cli ./cmd/concord-cli
```

## Quick start

```sh
concord-cli keygen
export CONCORD_SECRET=6634...f969
export CONCORD_RELAYS=wss://relay.example

concord-cli --relay "$CONCORD_RELAYS" create --name "Example"
concord-cli --relay "$CONCORD_RELAYS" channels --community <community-id>
concord-cli --relay "$CONCORD_RELAYS" send \
  --community <community-id> --channel <channel-id> --text "hello"
concord-cli --relay "$CONCORD_RELAYS" listen --community <community-id>
```

State is stored in SQLite (default `~/.concord/store.db`). Use `--offline` to
compose and store events without relays.

## License

Public domain, under the [Unlicense](LICENSE).
