# AGENTS.md

Guidance for agents working in this repository.

## What this is

A Go implementation of the **Concord Protocol** (CORD-01..08) over Nostr: a
reusable core "engine" that the CLI and GUI both build on.

Module: `github.com/nosuta/concord-go` · Toolchain: Go 1.26.

## Architecture rules (do not break)

- **The engine knows nothing about I/O.** Packages under `pkg/` and `internal/`
  must not import `fmt` for printing, `os.Stdin`/`os.Stdout`, `flag`, or any
  other I/O framework. User-facing input/output travels as structs and
  channels; every long-running operation takes a `context.Context`.
- **`client.Client` is the only frontend entry point.** CLI, GUI, and tests
  talk to `client` only. `pkg/*` are low-level building blocks that `client`
  (and tests) call directly; do not add frontend concerns there.
- **`cmd/concord-cli` stays thin.** It owns the process boundary — flags,
  files, stdout/stderr, signals — and delegates all protocol work to
  `client.Client`. Do not reimplement engine logic in the CLI.
- **`pkg/wire` encodes the byte-level conventions** (JSON field order,
  decimal/hex forms, size and timestamp checks). It is public so frontend
  modules can share those rules; interoperability depends on it, so treat
  changes there as protocol changes.

## Repository layout

```
go.work         Go workspace tying the three modules (., av, gui/go) into one
                module graph for local development; ./... still stops at
                module boundaries
pkg/            ckdf, giftwrap, stream, community, invite, rekey, store,
                ephemeral, communitylist, pins, voice, wire  (low-level, reusable)
                (relay pooling is part of the fork's core `nostr` package;
                 I/O-free Blossom helpers live in
                 github.com/nosuta/nostr/nipb0/blossom)
pkg/store/      Store interface, MemStore, PutNew/IDs, Syncer, storetest suite
pkg/store/sqlitestore/  pure-Go SQLite implementation (modernc, no CGO)
pkg/wire/       wire-format helpers (public: the GUI and bots import them)
client/         engine facade: Client, event bus, Session, and the warm-open
                caches (persisted fold snapshot, opened rumors, latest watermark)
cmd/concord-cli/  thin CLI (see cmd/concord-cli/README.md)
cmd/concord-broker/  blind CORD-07 SFU token broker (HTTP service)
av/             separate Go module (github.com/nosuta/concord-go/av): headless
                CORD-07 bot (bot pkg + cmd/concord-av-bot) using LiveKit/pion;
                build/test it with `cd av && go build ./... && go test ./...`
gui/            separate Flutter + godash module (Phase 13): thin Dart UI over
                client.Client via RPC; widget tests in gui/test, real-engine E2E
                integration tests in gui/integration_test (headless Web
                `web-server` device only — see gui/README.md). The Go side is
                the `gui/go` module.
```

## Dependencies

- **Nostr library is our own client-only fork.** All modules depend on
  `github.com/nosuta/nostr` (a published tag, currently `v0.3.0`) with no
  `replace`; the module used to be `fiatjaf.com/nostr` and was renamed in
  `v0.2.0`, and `v0.3.0` removed the relay/server packages (`khatru`,
  `eventstore`, `schema`, `nip86`, `sdk`). The fork's checkout is the
  `../nostr` sibling (upstream repo `github.com/nosuta/nostr`, branch
  `tinygo`). Change it *in that repository*
  and publish a new tag; do not vendor or patch it from here. The generic
  The relay pool (AUTH dedup, cooldowns, filter merging) is part of the core
  `nostr` package, and the I/O-free BUD-02/11 helpers live in `nipb0/blossom`;
  both are in the fork for the same reason. Because the
  fork rewrites its own imports, merging upstream `fiatjaf.com/nostr`
  requires re-running the import rewrite (see the fork's history).
- **Go workspace.** `go.work` at the root covers the root, `av` and `gui/go`
  modules so local development resolves one consistent module graph (e.g.
  `go build ./... ./av/... ./gui/go/...`). It holds a workspace-only
  `replace` pinning a post-split `google.golang.org/genproto`: the GUI license
  tooling and LiveKit's cel-go dependency would otherwise resolve the same
  packages from the monolith and the split modules. The module `go.mod` files
  stay independent — run `go mod tidy` per module, and keep `go.work.sum`
  committed with `go.work`.
- Sibling checkouts for the GUI. `gui/go/go.mod` replace-references `../godash`,
  so a full GUI build needs that checkout present next to this repository.
  `github.com/nosuta/go-wasmsqlite` is a published module used as-is (currently
  v0.5.1: it initializes the SQLite JS module once per Worker, which the Web
  open retry depends on); its checkout is only needed to change the driver.
  They are separate repositories with their own commits — change
  them there, not as a side effect of a concord commit (e.g. the OPFS
  `unlock-asap` support lives in `../go-wasmsqlite`).
- `modernc.org/sqlite` is the native (CLI/GUI-native) driver and is pure Go:
  keep it CGO-free and do not add C-based SQLite drivers. On Web the frontend
  provides the driver (`godash` → `go-wasmsqlite`, OPFS): see
  `pkg/store/sqlitestore/driver_js.go` and `gui/go/rpc/open_js.go`.
- Adding a dependency: edit `go.mod`/`go.sum` via `go get`/`go mod tidy`, and
  confirm the build still works offline if the module cache already has it.
  After changing `gui/proto/*.proto`, regenerate the (gitignored) Go + Dart
  bindings with `godash proto` before building the GUI.

## Verify before finishing

Run all of these and make them pass:

```sh
gofmt -l .            # list unformatted files; must be empty
go build ./...
go vet ./...
go test -race ./...   # or: go test -race -count=1 ./...  to bypass cache
cd av && go build ./... && go vet ./... && go test ./...       # separate module
cd gui/go && go build ./... && go vet ./... && go test ./...   # GUI Go module

# or, from the workspace root (./... alone does not cross module boundaries):
go build ./... ./av/... ./gui/go/... && go vet ./... ./av/... ./gui/go/...
```

For the GUI Dart side, `cd gui && flutter analyze && flutter test` (requires
Flutter and, after proto changes, `godash proto` first). The Go GUI module is
part of the verification above.

## GUI integration tests (headless)

The real-engine E2E test (`gui/integration_test/offline_smoke_test.dart`) boots
the app through the godash bridge and drives the offline flow. Runs are
**headless** and **must use the Web `web-server` device** — never `-d chrome`
and never a desktop device. Flutter serves the app; ChromeDriver drives a
headless Chrome against it and writes screenshots to `build/screenshots/`. The
COOP/COEP headers are required for OPFS.

```sh
cd gui
chromedriver --port=4444 &   # must be on $PATH
flutter drive \
  --driver=test_driver/integration_test.dart \
  --target=integration_test/offline_smoke_test.dart \
  -d web-server --browser-name=chrome --web-port=8080 \
  --web-header=Cross-Origin-Opener-Policy=same-origin \
  --web-header=Cross-Origin-Embedder-Policy=require-corp
```

> For `--release --wasm` (the production Web compiler), **omit the two
> `--web-header` COOP/COEP flags**: the `--wasm` dev server already sends
> `Cross-Origin-Embedder-Policy: credentialless` + `Cross-Origin-Opener-Policy:
> same-origin` (enough for OPFS and the SharedArrayBuffer ring). Passing a second
> COEP header makes the response invalid and the browser blocks sub-resources
> with `coep-frame-resource-needs-coep-header`, including the godash worker
> script (the app then boots to the worker-crash screen). Non-wasm drives still
> need the flags.

Debugging the GUI through the integration test is the supported path: add
breakpoints, logging, or extra steps to the test (and the helpers in
`integration_test/support/`) rather than running the app interactively. See
`gui/README.md` and the upstream docs ([integration tests](https://docs.flutter.dev/testing/integration-tests),
[driver tests with Web](https://github.com/flutter/flutter/blob/main/docs/contributing/testing/Running-Flutter-Driver-tests-with-Web.md)).

## Live test account (`CONCORD_SECRET`)

The repo root has an untracked `.env` holding a `CONCORD_SECRET` (64-char hex
private key) for live/interop and integration testing. Load it into the
environment (never commit it, never echo it, keep it out of logs):

```sh
set -a; . .env; set +a
```

That account is already a member of these communities, which makes them good
live fixtures (metadata/media, compaction/refounding, and messaging):

- **Vector Community** — CORD-02 §6 icon **and** banner (compacted/refounded:
  exercises the CORD-06 compaction seed path).
- **Nostr Talk** — icon only (no banner).
- plus a few other throwaway test communities.

These are real community keys, so use them only for read/verify flows unless a
test explicitly needs to write, and prefer a throwaway community for mutations.

The same `.env` holds `BLOSSOM_SERVER` (the live Blossom server, e.g.
`https://blossom.ditto.pub`). `gui/integration_test/live_smoke_test.dart` reads
it (with `CONCORD_SECRET`) via `--dart-define-from-file=../.env` and, when set,
runs a live upload→fetch→decrypt round-trip. New installs otherwise default to
that same server (change it in Settings).

**NIP-07 without an extension:** `gui/integration_test/nip07_smoke_test.dart`
logs in through the NIP-07 path with no browser extension by installing a fake
`window.nostr` (`integration_test/support/fake_nip07_web.dart`) backed by the
same `CONCORD_SECRET`. The fake delegates signing and NIP-44 to the engine's
gated `DevSigner` RPCs (`gui/go/rpc/devsigner.go`; `EnableDevSigner` in
`app.proto`), which are inert until the harness enables them and are never
called by the app. Rebuild the served worker after a Go change, since the
DevSigner is compiled in
(`GOOS=js GOARCH=wasm go build -C gui/go -tags debug -o gui/web/worker.wasm`).

## Persisted warm-open caches (do not break)

Opening a community on Web is dominated by relay round-trips plus NIP-44/Schnorr
work, so the engine persists what it derives and revalidates it cheaply on the
next start. These blobs are **trusted local caches**; each has an explicit
invalidation rule and the crypto checks still run the first time. Keep them
consistent when you touch the store or session fold:

- `concord/opened/<community>/<address>` — each state-plane wrap's decrypted
  rumor (`client/session.go` `foldStored`/`loadOpenedCache`). A version field
  discards a stale cache; a miss falls back to opening the wraps (P0-B).
- `concord/fold/<account>/<community>` — the folded `community.State` plus a
  SHA-256 of the stored state-plane wrap ids it was folded from
  (`client/foldsnapshot.go`, `pkg/community/snapshot.go`). `Load` restores it
  only when the digest matches and the snapshot's Access matches the session's;
  otherwise it folds and re-persists. `Session.sync` persists after a pass.
- `concord/latest/<account>/<community>` — per-channel newest-message watermark
  (`client/latestpersist.go`). Reused only while the channel's current
  Chat-Plane scope's newest stored wrap id is unchanged (a sound freshness
  bound: an older late arrival cannot change the newest id or "latest").
- `concord/gui/relay-cooldowns` — relay connect-failure cooldowns
  (`github.com/nosuta/nostr` `CooldownStore`, wired by `gui/go/rpc`). A failed relay is
  skipped across runs until its cooldown ends; the pool falls back to the full
  set when every relay is cooling down.
- `events.rumor` (SQLite column) — the decrypted rumor of a stored chat wrap,
  written once when the wrap is first opened and verified (`ApplyOpened` and the
  `queryOpened` read helper, `client/session.go`; STORE_TODO S2). A read returns
  it with the wrap, so a warm chat open decrypts nothing. `Put` is an UPSERT that
  leaves the column untouched, so a re-sync cannot drop a cached rumor; a missing
  rumor falls back to opening the wrap. The state planes keep their per-scope
  blob cache (above) instead.
- The Syncer (`pkg/store/sync.go`) coalesces a pass into one request per relay
  (`BatchFetcher`/`SyncScopes`) and writes pages with `Store.PutNew`.

## Conventions

- **Comments in English**, including when a task or discussion is in another
  language.
- Write Go doc comments on exported identifiers; explain *why*, not *what*.
- Follow the existing error style: sentinel `errors.New("package: ...")` values,
  wrapped with `fmt.Errorf("...: %w", err)`.
- Keep package APIs small; add a low-level primitive only when a caller needs
  it, and keep it free of frontend assumptions.
- Tests: `pkg/store` implementations must pass the shared `storetest` suite;
  `client` tests use the in-memory fake relay pool (`client/fake_test.go`);
  CLI tests exercise the offline path (`--offline`).
- Do not commit unless explicitly asked. Leave changes uncommitted by default.

## Roadmap status

Done: Phases 0–6, 7 (CORD-06 rekey/refounding facade: Refound,
AdoptBaseRekey, AdoptChannelRekeys), 8 (store + sqlitestore + differential
sync), 9 (client facade, event bus, sessions, admin/invite APIs), 10 (CLI),
11 (CORD-08 disappearing messages, stretch). Also done: the first-load/warm-load
performance work (P0–P2 + follow-ups — batched sync, persisted opened-rumor/fold
watermark caches, explicit full-sync, Web OPFS reload fix), verified live on Web.

Open: CORD-06 live verification, interop fixtures/live verification, CORD-07
Flutter GUI + video/screenshare and the manual Armada browser confirmation
(engine, broker, CLI `call`, and the `av/` headless bot landed; bot×2 E2EE verified
against a local livekit-server and Armada's production broker/SFU, media layer
byte-matched to livekit-client), Phase 13 (GUI via godash + Flutter), and the
November 2026 spec revision catch-up ("Roles v2" wave, Concord PR #23/#25 —
Phase R1 foundation done, the Roles v2 read path (R2a) is done; R2b/R3/R4 are
done; P2P voice over iroh was researched but WITHDRAWN (cost of RFC 7250 RPK
support); the brokered CORD-07 §2 call path remains. GUI work (Phase 13) is
next.)
