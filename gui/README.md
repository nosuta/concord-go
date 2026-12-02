# godash starter

A minimal Flutter + Go/TinyGo project template powered by [godash](https://github.com/nosuta/godash).

## What is included

- A single `EchoService` RPC example using godash's Bridge/Transport
- A `CounterService` demo that persists a number in SQLite (`go/rpc/entrypoint.go`
  opens the database godash hands to `EntryPoint`)
- Protobuf code generation wired to godash's custom generators
- The `native_internal` Flutter plugin for native FFI, materialised into
  `.godash/native_internal` by the CLI

## What is NOT included (you own these)

- `lib/main.dart` — your UI
- `proto/*.proto` — your services (all files are compiled, not just `echo.proto`)
- `go/rpc/*_server.go` — your handler implementations (structs named
  `<Service>Server` that implement the generated `<Service>RPCHandler` interfaces)
- `go/rpc/entrypoint.go` — your app init. The template ships one that opens the
  SQLite database; godash only writes a no-op default when the file is missing,
  so your edits are preserved.
- `pubspec.yaml`, `go.mod` — your dependencies and module name
- `core.env` — your NDK path, lib name, etc.

Everything else (the `main*.go` wiring, the RPC dispatch, the web worker
template, the TinyGo `wasm_exec.js`, the licenses template, the native
bridge plugin) is owned by godash and regenerated/extracted on every
`godash prepare` or build.

## SQLite persistence

`go/rpc/entrypoint.go` opens the per-install database with
`sqlite.Open(databasePath)` and creates the `counters` table. `CounterServer`
reads and updates it, and `lib/main.dart` shows a button that increments the
stored value. The value survives native app restarts and web page reloads
(OPFS). `database/sql` is used as usual; godash picks the driver:

- native: `modernc.org/sqlite` (pure Go, no cgo)
- web: `github.com/nosuta/go-wasmsqlite` + OPFS

The web worker needs `web/sqlite3.js` and `web/sqlite3.wasm`; `godash web run`
and `godash web build` download them automatically when missing. OPFS also
requires cross-origin isolation, so `godash web run` sends the COOP/COEP
headers (`web/_headers` does the same for production hosting).

## Build with the `godash` CLI

The `godash` CLI replaces the legacy Makefile and is the single entry point
for everything:

```sh
# Verify required tools are installed
godash doctor

# Initialise / regenerate derived files
godash prepare

# Build for each target
godash web build                   # Web release
godash web run                     # Web dev server
godash android apk                 # Android APK
godash ios                         # iOS .app
godash macos build                 # macOS .app
godash macos run                   # Run macOS app

# Clean build artifacts
godash clean
godash reset                       # also remove generated platform dirs

# Pull in new godash changes
godash upgrade
```

Run `godash help` (or `godash help <subcommand>`) for the full reference.

## Integration tests

`integration_test/` boots the **real** app (Go engine through the godash
bridge) and drives the full offline flow: generate an identity, create a
community, create a channel, send a message, and confirm it appears. Each step
takes a screenshot.

Runs are **headless** and always target the Web **`web-server`** device — never
`-d chrome` and never a desktop device. ChromeDriver drives a headless Chrome
(`--headless` defaults to on) against the served app, and the driver writes the
screenshots to `build/screenshots/`:

```sh
# ChromeDriver must be on $PATH and listening on port 4444.
chromedriver --port=4444 &

flutter drive \
  --driver=test_driver/integration_test.dart \
  --target=integration_test/offline_smoke_test.dart \
  -d web-server --browser-name=chrome --web-port=8080 \
  --web-header=Cross-Origin-Opener-Policy=same-origin \
  --web-header=Cross-Origin-Embedder-Policy=require-corp
```

`--browser-name=chrome` and `--headless` are the defaults, shown here for
clarity; `--web-port=8080` pins the dev-server port so the run is reproducible.
Because the device is `web-server`, Flutter does not launch the browser itself:
the tool serves the app and ChromeDriver launches headless Chrome against it.

The COOP/COEP headers are required for OPFS (`go-wasmsqlite`); without them the
engine fails to open its database. ChromeDriver launches Chrome with a fresh
temporary profile, so OPFS starts empty and the test always begins at
onboarding.

Debugging the GUI through the integration test is the supported path: add
breakpoints, logging, or extra steps to `offline_smoke_test.dart` (and the
helpers in `integration_test/support/`) instead of running the app
interactively. `godash web run` is still useful for eyeballing the UI, but the
integration test is what exercises the real engine end to end.

Notes:

- Screenshots use the official `binding.takeScreenshot` path; the driver's
  `onScreenshot` writes the PNGs.
- The non-web `captureScreenshot` fallback (a `RenderRepaintBoundary` rendered
  to a PNG, used for the old desktop debugging flow) remains in
  `integration_test/support/platform_io.dart`, but desktop is not part of the
  supported flow.
- If `flutter drive` stalls at `Waiting for connection from debug service`,
  check that `chromedriver --port=4444` is running and on `$PATH`. When the app
  serves correctly the tool logs `is being served at http://localhost:<port>`;
  a failure after that points at the WebDriver setup, not the app.

References: [Flutter integration tests](https://docs.flutter.dev/testing/integration-tests)
and [Running Flutter Driver tests with Web](https://github.com/flutter/flutter/blob/main/docs/contributing/testing/Running-Flutter-Driver-tests-with-Web.md).

## Release smoke (headless, no integration_test)

`flutter drive --release --wasm` — the production Web build mode — **fails at
boot** in the integration_test harness (`Instance of 'minified:Class...'`, no
screenshots, with and without the SharedArrayBuffer ring), so it cannot verify a
release. Use the standalone smoke instead: it builds the real production bundle
(`godash web build` = TinyGo worker + dart2wasm), serves it with COOP/COEP, loads
it in headless Chrome via ChromeDriver, and fails on a fatal browser-console
signal — an uncaught exception, `__godash_worker_fatal__`, a Go panic/trap — or
if the Flutter view never renders. This is the automated version of manually
reloading the release and watching the console, and it catches the class of bug
that froze the release (an uncaught per-frame exception / worker death).

```sh
# chromedriver must be on $PATH (the script starts one if none is running).
scripts/web-smoke.sh                # build release, ring on (default)
scripts/web-smoke.sh --no-sab       # build release with CONCORD_SAB_RING=false
scripts/web-smoke.sh --skip-build   # reuse the current build/web
```

`tool/web_smoke.dart` is the underlying server + ChromeDriver driver (dart:io
only, no extra deps). It prints `web_smoke: OK` and exits 0 on success, or
`web_smoke: FAIL` with the offending console lines and exits 1.

## Live smoke (real account)

`integration_test/live_smoke_test.dart` logs in with a real account and asserts
the engine loads the account's real communities over real relays. The secret is
read from `--dart-define=CONCORD_SECRET=...` (or
`--dart-define-from-file=../.env`, which keeps it out of the command line and
logs); without it the test is skipped.

```sh
chromedriver --port=4444 &
flutter drive \
  --driver=test_driver/integration_test.dart \
  --target=integration_test/live_smoke_test.dart \
  -d web-server --browser-name=chrome --web-port=8080 \
  --web-header=Cross-Origin-Opener-Policy=same-origin \
  --web-header=Cross-Origin-Embedder-Policy=require-corp \
  --dart-define-from-file=../.env
```

Note on `--release --wasm`: it **works**, but do **not** also pass
`--web-header=Cross-Origin-Embedder-Policy=...`. Flutter's `--wasm` dev server
already sends `Cross-Origin-Embedder-Policy: credentialless` (plus
`Cross-Origin-Opener-Policy: same-origin`), which is enough for cross-origin
isolation (OPFS + the SharedArrayBuffer ring). Adding a second COEP header makes
the response invalid, and the browser then blocks sub-resources with
`coep-frame-resource-needs-coep-header` — notably the godash worker script, so
the app boots to the worker-crash screen. For non-wasm (debug / `--release`
dart2js) keep the `--web-header` COOP/COEP flags, because that server does not
add them.

## NIP-07 smoke (no browser extension)

`integration_test/nip07_smoke_test.dart` logs in through the **NIP-07 path**
with no extension installed: the test installs a fake `window.nostr`
(`integration_test/support/fake_nip07_web.dart`) backed by the same
`CONCORD_SECRET`, so the external-account flow (Go→Dart reverse calls, per-wrap
NIP-44) runs headlessly. The fake delegates signing and NIP-44 to the engine's
gated `DevSigner` RPCs (`gui/go/rpc/devsigner.go`, `EnableDevSigner` in
`app.proto`), which are inert until the harness enables them and are never
called by the app. Run it like the live smoke:

```sh
chromedriver --port=4444 &
flutter drive \
  --driver=test_driver/integration_test.dart \
  --target=integration_test/nip07_smoke_test.dart \
  -d web-server --browser-name=chrome --web-port=8080 \
  --dart-define-from-file=../.env
```

The `DevSigner` RPCs are Go code, so the served worker must be rebuilt after a
change (`godash web build`, or
`GOOS=js GOARCH=wasm go build -C go -tags debug -o ../web/worker.wasm`).

```sh
chromedriver --port=4444 &
flutter drive \
  --driver=test_driver/integration_test.dart \
  --target=integration_test/nip07_smoke_test.dart \
  -d web-server --browser-name=chrome --web-port=8080 \
  --release --wasm --dart-define-from-file=../.env
```

Use `--release --wasm` (no `--web-header` flags): it gives cross-origin
isolation for OPFS. A **non-wasm** debug drive must instead pass the
`--web-header=Cross-Origin-Opener-Policy=same-origin` +
`--web-header=Cross-Origin-Embedder-Policy=require-corp` flags, or OPFS is
unavailable and sqlite fails to open.

## How the package boundary works

The template does NOT vendor any godash source. Instead:

- `pubspec.yaml` depends on `godash` via `path: ../../godash` (local
  development) and on `native_internal: path: .godash/native_internal`
  (materialised by the CLI).
- `gui/go/go.mod` requires `github.com/nosuta/godash/v2` and replace-references
  `../../../godash` for local development. The repository root's `go.work`
  also includes this module, so the Godash Go side and the engine share one
  module graph during development.
- On every `godash prepare` (and every build), godash:
  - resolves the godash source directory from the project's Go module graph
    (`$GODASH_MODULE_DIR`),
  - extracts the web platform assets (index.html, worker.js, …) from
    embedded data into `<project>/web/`,
  - regenerates `go/main*.go`, `go/rpc/rpc_handler.go` and
    `go/rpc/hot_handler.go` from the discovered services in
    `go/pb/*.godash.go`,
  - runs `go-licenses` to produce `lib/licenses/licenses.g.dart`,
  - copies the `native_internal` plugin shell into `.godash/native_internal`
    and builds the Go native library for the target platform into it.

No local godash checkout is required. Path-replace projects (local
development or a fork) still work: the CLI provisions the declared checkout
automatically if it is missing. Override the source with `GODASH_REPO` /
`GODASH_REF`, or set `GODASH_NO_PROVISION=1` to manage it yourself.

This means **there is no template-level merge on upgrade**. To pick up
new godash releases, run `godash upgrade`.

## Directory layout

```
.
├── README.md
├── .gitignore              # gitignores godash-generated files
├── analysis_options.yaml   # Flutter analysis config
├── core.env                # NDK_PATH etc.
├── pubspec.yaml            # deps: godash, native_internal
├── proto/
│   ├── echo.proto          # example RPC + hot-path service
│   └── counter.proto       # SQLite-backed counter demo (all *.proto compile)
├── go/
│   ├── go.mod              # module + godash require
│   ├── go.sum
│   ├── pb/                 # .gitignore — generated by godash
│   ├── build/              # .gitignore
│   ├── main*.go            # .gitignore — generated by godash
│   ├── rpc/
│   │   ├── *_server.go     # YOUR handlers (EchoServer, CounterServer, etc.)
│   │   ├── rpc_handler.go  # .gitignore — generated by godash
│   │   ├── hot_handler.go  # .gitignore — generated by godash
│   │   └── entrypoint.go   # YOUR app init (opens the SQLite database)
│   └── cmd/                # .gitignore
├── lib/
│   ├── main.dart            # YOUR UI
│   ├── app_encryption_key/  # YOUR encryption key handling
│   ├── pb/                  # .gitignore — generated by godash
│   ├── version/             # .gitignore — generated by godash
│   └── licenses/            # .gitignore — generated by godash
├── .godash/                # .gitignore — materialised native_internal plugin
└── web/                    # .gitignore — extracted by godash from embed
```

## Generating a new project from this template

Use the `godash` CLI:

```sh
# Install godash
go install github.com/nosuta/godash/v2/cmd/godash@latest

# Create a new project (interactive)
godash
```

The template is embedded in the CLI, so `godash new` works offline and is
version-locked to the installed godash. To scaffold from a custom local or
remote template instead, set `GODASH_TEMPLATE`:

```sh
GODASH_TEMPLATE=/path/to/custom/template godash
GODASH_TEMPLATE=https://github.com/you/your-template godash
```

## Upgrading godash

```sh
godash upgrade
```

For this template (a version-pinned project), `godash upgrade` runs
`flutter pub upgrade godash native_internal` and `go get -u
github.com/nosuta/godash/v2`, then re-runs `godash prepare` to regenerate
derived files and refresh `.godash/native_internal`.

For path-replace projects (local development or a fork), it runs `git pull`
in the declared godash checkout instead of the package upgrades.
