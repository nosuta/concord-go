#!/usr/bin/env bash
#
# Build the Concord web GUI (godash + Flutter/WASM) and stage it in public/
# for Cloudflare Pages.
#
# Cloudflare Pages project settings:
#   Build command:     ./scripts/build-cloudflare-pages.sh
#   Build output dir:  public
#
# The script stages the Cloudflare-specific host files as well:
#   _redirects  /invite/* -> /index.html 200  (SPA invite URL routes)
#   _headers    COOP/COEP + application/wasm  (OPFS/SQLite + worker)
#
# The Cloudflare build image ships neither Flutter nor TinyGo (and its Go may be
# too old), so on Linux this script downloads a pinned toolchain into
# $TOOLCHAIN_DIR (~185 MB TinyGo + ~70 MB Go + ~1 GB Flutter + protoc) and
# prepends it to PATH. On other hosts the tools must already be installed.
#
# Environment overrides:
#   TOOLCHAIN_DIR       where Linux toolchains are cached (default ~/.cache/concord-pages-toolchain)
#   GODASH_CLI_VERSION  godash CLI version to `go install` (default: latest)
#   GODASH_REPO/REF     source checkout of github.com/nosuta/godash/v2 (path replace)
#
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GUI_DIR="$ROOT_DIR/gui"
PUBLIC_DIR="$ROOT_DIR/public"
BUILD_WEB_DIR="$GUI_DIR/build/web"

# Pinned Linux toolchain (Cloudflare Pages runs Ubuntu x86_64).
#
# Flutter comes from the stable channel and is resolved from the official
# manifest at build time so the newest stable release is used. This applies to
# the Pages build only; local development keeps using the developer's own
# Flutter (master). The pinned fallback keeps builds working if the manifest
# cannot be read.
FLUTTER_MANIFEST_URL="https://storage.googleapis.com/flutter_infra_release/releases/releases_linux.json"
FLUTTER_FALLBACK_VERSION="3.47.5"
FLUTTER_FALLBACK_SHA256="2132e990f236f8d22e7c6314b29a191a95b10d7cbcfec9b4e2e303d996652cbb"
GO_VERSION="1.27.0"
GO_SHA256="675c26c449cbb18fc24b74650de1eabbae6e16f64326fd85a283fb3b58280685"
TINYGO_VERSION="0.44.0"
TINYGO_SHA256="ed0f45543a49ff2a99120a5a1b8814a0750e1fda1a66f8e2a0a172576134aaf9"
PROTOC_VERSION="35.1"
PROTOC_SHA256="6930ebf62bd4ea607b98fff052596c6ee564b9835b4ce172c75a3f53ae9d91b7"

TOOLCHAIN_DIR="${TOOLCHAIN_DIR:-$HOME/.cache/concord-pages-toolchain}"

log() { printf '\n==> %s\n' "$*"; }
die() { echo "error: $*" >&2; exit 1; }

# --- toolchain provisioning (Linux only) ------------------------------------
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

download_verified() {
  local url="$1" dest="$2" want="$3"
  if [ -f "$dest" ] && [ "$(sha256_of "$dest")" = "$want" ]; then
    return
  fi
  log "Downloading $url"
  curl -fL --retry 3 --retry-delay 2 -o "$dest.part" "$url"
  local got
  got="$(sha256_of "$dest.part")"
  [ "$got" = "$want" ] || die "checksum mismatch for $url (got $got, want $want)"
  mv "$dest.part" "$dest"
}

extract_zip() {
  if command -v unzip >/dev/null 2>&1; then
    unzip -oq "$1" -d "$2"
  else
    python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$1" "$2"
  fi
}

# flutter_stable_release prints "<version> <sha256> <url>" for the current
# stable release, read from the official Linux release manifest.
flutter_stable_release() {
  curl -fsSL "$FLUTTER_MANIFEST_URL" | python3 -c '
import json, sys
m = json.load(sys.stdin)
r = next(x for x in m["releases"] if x["hash"] == m["current_release"]["stable"])
print(r["version"], r["sha256"], m["base_url"].rstrip("/") + "/" + r["archive"])
'
}

install_linux_toolchain() {
  mkdir -p "$TOOLCHAIN_DIR"

  if [ ! -x "$TOOLCHAIN_DIR/go/bin/go" ]; then
    download_verified "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" \
      "$TOOLCHAIN_DIR/go.tar.gz" "$GO_SHA256"
    rm -rf "$TOOLCHAIN_DIR/go"
    tar -xzf "$TOOLCHAIN_DIR/go.tar.gz" -C "$TOOLCHAIN_DIR"
  fi
  export PATH="$TOOLCHAIN_DIR/go/bin:$PATH"

  if [ ! -x "$TOOLCHAIN_DIR/tinygo/bin/tinygo" ]; then
    download_verified \
      "https://github.com/tinygo-org/tinygo/releases/download/v${TINYGO_VERSION}/tinygo${TINYGO_VERSION}.linux-amd64.tar.gz" \
      "$TOOLCHAIN_DIR/tinygo.tar.gz" "$TINYGO_SHA256"
    rm -rf "$TOOLCHAIN_DIR/tinygo"
    tar -xzf "$TOOLCHAIN_DIR/tinygo.tar.gz" -C "$TOOLCHAIN_DIR"
  fi
  export PATH="$TOOLCHAIN_DIR/tinygo/bin:$PATH"

  if [ ! -x "$TOOLCHAIN_DIR/flutter/bin/flutter" ]; then
    flutter_version="$FLUTTER_FALLBACK_VERSION"
    flutter_sha="$FLUTTER_FALLBACK_SHA256"
    flutter_url="https://storage.googleapis.com/flutter_infra_release/releases/stable/linux/flutter_linux_${FLUTTER_FALLBACK_VERSION}-stable.tar.xz"
    if command -v python3 >/dev/null 2>&1; then
      if resolved="$(flutter_stable_release)"; then
        read -r flutter_version flutter_sha flutter_url <<<"$resolved"
        log "Flutter stable channel: $flutter_version"
      else
        log "Could not read the Flutter manifest; using pinned $flutter_version"
      fi
    fi
    download_verified "$flutter_url" "$TOOLCHAIN_DIR/flutter.tar.xz" "$flutter_sha"
    rm -rf "$TOOLCHAIN_DIR/flutter"
    tar -xJf "$TOOLCHAIN_DIR/flutter.tar.xz" -C "$TOOLCHAIN_DIR"
  fi
  export PATH="$TOOLCHAIN_DIR/flutter/bin:$PATH"

  # godash regenerates protobuf via protoc, which the image does not ship.
  if [ ! -x "$TOOLCHAIN_DIR/protoc/bin/protoc" ]; then
    download_verified \
      "https://github.com/protocolbuffers/protobuf/releases/download/v${PROTOC_VERSION}/protoc-${PROTOC_VERSION}-linux-x86_64.zip" \
      "$TOOLCHAIN_DIR/protoc.zip" "$PROTOC_SHA256"
    rm -rf "$TOOLCHAIN_DIR/protoc"
    mkdir -p "$TOOLCHAIN_DIR/protoc"
    extract_zip "$TOOLCHAIN_DIR/protoc.zip" "$TOOLCHAIN_DIR/protoc"
    # Python's zipfile does not restore the exec bit.
    chmod +x "$TOOLCHAIN_DIR/protoc/bin/protoc"
  fi
  export PATH="$TOOLCHAIN_DIR/protoc/bin:$PATH"
}

require() {
  command -v "$1" >/dev/null 2>&1 || die "required tool '$1' not found on PATH"
}

require git
require curl
require tar

if [ "$(uname -s)" = "Linux" ]; then
  [ "$(uname -m)" = "x86_64" ] || die "only linux-x86_64 toolchains are provisioned"
  log "Ensuring Linux toolchain in $TOOLCHAIN_DIR"
  install_linux_toolchain
fi

require go
require flutter
require tinygo
require protoc

# `dart pub global activate protoc_plugin` (run by godash) installs
# protoc-gen-dart here; protoc must find it on PATH.
export PATH="$HOME/.pub-cache/bin:$PATH"
export CI=true
flutter --disable-analytics >/dev/null 2>&1 || true
dart --disable-analytics >/dev/null 2>&1 || true
flutter config --enable-web >/dev/null 2>&1 || true

# --- install the godash CLI --------------------------------------------------
log "Installing the godash CLI"
GOBIN_DIR="$(go env GOBIN)"
[ -n "$GOBIN_DIR" ] || GOBIN_DIR="$(go env GOPATH)/bin"
export PATH="$GOBIN_DIR:$PATH"
if ! command -v godash >/dev/null 2>&1; then
  go install "github.com/nosuta/godash/v2/cmd/godash@${GODASH_CLI_VERSION:-latest}"
fi

# The GUI declares godash as a path replace, so its source must exist as a
# sibling of this checkout. `github.com/nosuta/nostr` is a normal tagged
# dependency (fetched by the module proxy), not a sibling.
GODASH_DIR="$ROOT_DIR/../godash"
if [ ! -f "$GODASH_DIR/go.mod" ]; then
  log "Provisioning godash at $GODASH_DIR"
  # Pin the release declared in gui/go/go.mod. With a path replace the checkout
  # is authoritative, so tracking the default branch would silently change what
  # gets built.
  git clone --depth 1 --branch "${GODASH_REF:-v2.8.1}" \
    "${GODASH_REPO:-https://github.com/nosuta/godash.git}" "$GODASH_DIR"
fi

# --- prepare the Go module ---------------------------------------------------
# Build the modules directly (GOWORK=off): go.work is a local-development aid
# and its workspace-only replace must not affect the deploy build. Workspace
# mode also rejects `-mod=mod`, which we need to let Go update the module files.
export GOWORK=off
export GOFLAGS="-mod=mod"

# gui/go/go.sum is committed, but the generated gui/pb package is not, while the
# handwritten rpc handlers import it: `go mod tidy` cannot resolve the package
# graph before protoc has run. Install the tools, generate the proto code, and
# only then tidy.
log "Installing Go tools"
(cd "$GUI_DIR/go" && go mod download && go install tool)

log "Generating protobuf code"
(cd "$GUI_DIR" && dart pub global activate protoc_plugin >/dev/null && godash proto)

log "Preparing the Go module (go.sum)"
(cd "$GUI_DIR/go" && go mod tidy)

# --- fresh public/ -----------------------------------------------------------
log "Preparing $PUBLIC_DIR"
rm -rf "$PUBLIC_DIR"
mkdir -p "$PUBLIC_DIR"

# --- build the web bundle ----------------------------------------------------
log "Building the web bundle (godash web build)"
(cd "$GUI_DIR" && godash web build)

# --- stage the build in public/ ---------------------------------------------
log "Copying $BUILD_WEB_DIR into $PUBLIC_DIR"
cp -R "$BUILD_WEB_DIR/." "$PUBLIC_DIR/"

# --- Cloudflare Pages routing -----------------------------------------------
# The app uses path routing, so a direct browser hit on /invite/<naddr> must
# reach index.html. Cloudflare Pages already falls back to the root index.html
# when there is no top-level 404.html, but an explicit rewrite keeps working if
# a 404 page is added later and documents the route contract. The fragment
# (#<token>) never reaches Cloudflare.
log "Writing $PUBLIC_DIR/_redirects"
cat > "$PUBLIC_DIR/_redirects" <<'EOF'
# CORD-05 invite URL routes: /invite/<naddr>#<fragment>
/invite/* /index.html 200
EOF

# --- Cloudflare Pages headers -----------------------------------------------
# Written last so the bundle's own `_headers` (web/_headers) cannot clobber it.
# OPFS/SQLite and the WebAssembly worker need cross-origin isolation
# (SharedArrayBuffer), and `.wasm` must be served as application/wasm.
log "Writing $PUBLIC_DIR/_headers"
cat > "$PUBLIC_DIR/_headers" <<'EOF'
/*
  Cross-Origin-Embedder-Policy: require-corp
  Cross-Origin-Opener-Policy: same-origin
  Strict-Transport-Security: max-age=63072000; includeSubDomains; preload

/*.wasm
  Content-Type: application/wasm
EOF

log "Done: $PUBLIC_DIR"
