# concord-cli

A thin command-line frontend for the Concord engine. The CLI owns only the
process boundary — flags, files, stdin/stdout/stderr, and signals — and
delegates all protocol work to [`client.Client`](../../client). It is not a
separate implementation: anything it can do, a GUI or another frontend can do
through the same engine API.

## Build

```sh
go build -o concord-cli ./cmd/concord-cli
```

## Key management

The CLI signs with a single Nostr secret key per invocation. Generate one with:

```sh
concord-cli keygen
# secret: 6634...f969
# pubkey: 7eab...13a2
```

Keep the `secret` private; it is the account identity. Provide it on every
other command with `--secret` or the `CONCORD_SECRET` environment variable:

```sh
export CONCORD_SECRET=6634...f969
```

Community access material, channel keys, and cached events are stored locally
in a SQLite database (default `~/.concord/store.db`, override with `--store`).
Everything is keyed by account, so one store can hold several identities.

## Global flags

| Flag | Default | Description |
|---|---|---|
| `--store <path>` | `~/.concord/store.db` | Local SQLite store. |
| `--secret <hex>` | `$CONCORD_SECRET` | Account secret key (64-char hex). |
| `--relay <url>` | `$CONCORD_RELAYS` (comma-separated) | Relay URL; repeat the flag for several. |
| `--offline` | off | Do not use relays: build and store events locally only. |

Global flags must precede the command:

```sh
concord-cli --store ./me.db --secret "$CONCORD_SECRET" --relay wss://relay.example communities
```

Without `--relay` and without `--offline`, the client runs with no relay pool;
commands that must publish (for example `send`) then fail. Offline mode is for
local composition and testing.

## Commands

### `create`

Create a new community owned by the account and print its id. When a relay
pool is available (a `--relay` or `--offline` run), `create` publishes the
genesis Control Plane editions: the vsk 0 community metadata (named after
`--name`, default `community`) and a public `general` channel. Other Concord
clients expect a genesis edition to exist.

```sh
concord-cli --relay wss://relay.example create --name "Example"
# aeb5...6287
concord-cli --offline --store ./me.db create --name "Local only"
# create the community without publishing anything:
concord-cli --relay wss://relay.example create --no-genesis
```

Without `--relay` and without `--offline`, the community is created locally
and no genesis editions are published.

### `communities`

List the communities the account has joined or created, as
`<community-id>  <account-pubkey>  [name]`.

```sh
concord-cli communities
```

### `channels`

List the channels the session holds keys for, as
`<channel-id>  <public|private>  <name>`.

```sh
concord-cli channels --community aeb5...6287
# d57a...20be  public  general
```

### `history`

Print a channel's stored messages, oldest first, from the local store (no
network). `--limit` caps how many of the newest messages are printed (default
50; `0` prints every stored message). Run `listen` once (or open the community
in another client) to fill the store.

```sh
concord-cli --offline --store ./me.db history --community aeb5...6287 --channel d57a...20be
# [aeb5.../d57a...] 7eab...13a2: hello
```

### `members`

List the Complete Memberlist (folded Guestbook minus bans).

```sh
concord-cli members --community aeb5...6287
```

### `channel-create`

Create a channel and print its id. `--private` mints an independent channel
key; the key is persisted in the store.

```sh
concord-cli channel-create --community aeb5...6287 --name general
concord-cli channel-create --community aeb5...6287 --name secret --private
```

### `channel-update`

Rename a channel, flip its visibility, or both. Omitted fields keep their
current value. Flipping a public channel private mints a fresh key at the
next epoch; the current members keep access only once the key is re-delivered.

```sh
concord-cli channel-update --community aeb5...6287 --channel d57a...20be --name general
concord-cli channel-update --community aeb5...6287 --channel d57a...20be --public
```

### `channel-delete`

Terminally delete a channel (its id can never be reused).

```sh
concord-cli channel-delete --community aeb5...6287 --channel d57a...20be
```

### `channel-rekey`

Rotate a private channel's key to the next epoch and deliver it only to
members who may view the channel. `invite --revoke` already rotates the keys a
link vended (see below); use this command for a leaked key with no link to
blame, or to retry a rotation the revoke could not perform. On a Roles v2
community the recipients are the members whose `VIEW_CHANNEL` holds (plus the
rotator and owner); a legacy community has no per-channel standing, so every
member receives the next key.

```sh
concord-cli channel-rekey --community aeb5...6287 --channel d57a...20be
# epoch: 2
```

### `send`

Send a chat message to a channel. When the Community has a disappearing
messages timer set (CORD-08), the message automatically carries the computed
NIP-40 expiration on both the rumor and the outer wrap.

```sh
concord-cli send --community aeb5...6287 --channel d57a...20be --text "hello"
```

### `refound`

Roll the Community to the next epoch, cryptographically cutting off the
`--remove`d members (CORD-06). The refounder must hold the staff control
root. The command prints the new epoch; survivors adopt the rotation when
they next `listen`. A session that was closed across one or more rotations
walks every missed epoch on its next open (`AdoptPendingRekeys`), so a
refounding no longer strands an offline member on the outgoing root; the
single-step primitive remains `AdoptBaseRekey`.

```sh
concord-cli refound --community aeb5...6287 --remove 9c01...44be
# epoch: 1
```

### `dissolve`

Seal a community read-only with the owner's signed tombstone (CORD-02 §9).
This is terminal: there is no un-dissolve, and every member client stops
writing once it folds the tombstone.

```sh
concord-cli dissolve --community aeb5...6287
# dissolved
```

### Roles (`role-create`, `role-update`, `roles`)

Roles are named permission bundles at a position. The owner is position 0,
the highest; role positions start at 1 (lower is higher). `--permissions`
takes the decimal bitfield; `--perm` adds a named bit and is repeatable.
Roles are server-scoped by default, or pass `--channel <hex>` for a
channel-scoped role.

```sh
concord-cli --relay wss://relay.example role-create --community aeb5...6287 \
  --name moderator --perm kick --perm ban --position 5
# 3f1c...9a02
concord-cli --relay wss://relay.example roles --community aeb5...6287
# 3f1c...9a02  5  24  server  moderator
```

Named permissions: `manage-roles`, `manage-channels`, `manage-metadata`,
`kick`, `ban`, `manage-messages`, `create-invite`, `view-audit-log`,
`mention-everyone`, `pin-messages`. `role-update` replaces the whole
definition, so repeat every field you want to keep.

### `grant`

Assign roles to a member (npub hex). Passing no `--role` revokes every role.
`--control-wrap` optionally carries the staff control key ciphertext.

```sh
concord-cli --relay wss://relay.example grant --community aeb5...6287 --member 9c01...44be --role 3f1c...9a02
concord-cli --relay wss://relay.example grant --community aeb5...6287 --member 9c01...44be
```

### `ban`

Replace the whole banlist with the given members.

```sh
concord-cli --relay wss://relay.example ban --community aeb5...6287 --member 9c01...44be
```

### `kick`

Remove a member (publishes an authorized Guestbook Kick).

```sh
concord-cli --relay wss://relay.example kick --community aeb5...6287 --member 9c01...44be
```

`grant`, `ban`, `kick` and `role-update` print a warning on stderr when a
private channel's key is still held by members the change cut off. The change
cannot recall the key; rotate the named channel with `channel-rekey`.

Conversely, when a change *grants* view, the session that made it immediately
delivers the current key to the newly entitled members (CORD-03 §5). A join is
answered the same way by the owner or the invite's attributed creator while
their session is running; the `Backfill access` control remains available for
retries.

### `metadata`

Publish a Community-metadata edition. `--timer <seconds>` sets the CORD-08
disappearing-messages timer (0 turns it off); after the change a timer notice
is posted into every channel the session holds keys for. `--relay` (repeatable)
sets the community's advertised relay set.

```sh
concord-cli metadata --community aeb5...6287 --name "Example" --description "A community"
concord-cli metadata --community aeb5...6287 --timer 2592000
concord-cli metadata --community aeb5...6287 --relay wss://relay.dreamith.to --relay wss://relay.ditto.pub
```

### `listen`

Subscribe to every plane and print live events until interrupted (Ctrl-C).
Stored chat history is not replayed here (it would flood the output); use
`history` to read a channel's backlog.

```sh
concord-cli listen --community aeb5...6287
# [aeb5.../d57a...] 7eab...13a2: hello
# [aeb5...] 7eab...13a2 set disappearing messages to 2592000s
# [aeb5...] 9c01...44be joined
# [aeb5...] edition vsk=2 v=3 by 7eab...13a2
```

Requires `--relay`. With `--offline` (or a session that has no relay set) there
is nothing to subscribe to, so `listen` runs the catch-up and exits instead of
waiting for live events.

### `invite`

Create an invite link and print the token, the shareable link fragment, the
link signer pubkey, and the encrypted bundle event JSON.

```sh
concord-cli invite --community aeb5...6287 --label lobby --expires 1900000000000
# token: 9f2c...01ab
# fragment: AQ...
# signer: 7d1e...
# bundle-event: {"id":"...","kind":33301,...}
```

Share the `bundle-event` JSON file and the `token` with the joiner. The link
signer secret is never printed or stored in the clear by the frontend: it goes
into the account's Invite List, so the link can still be managed after a
restart.

A link carries **no private channel keys by default**: joining grants access to
the public channels, which derive from the community root. To include specific
private channels, repeat `--channel` with their ids; the bundle then vends only
those keys.

```sh
concord-cli invite --community aeb5...6287 --label staff --channel 1f2c...9ab1
```

```sh
# List the links this account minted (newest first). A link whose epoch is
# behind the community's current epoch needs --refresh before it can carry new
# joiners across a Refounding.
concord-cli invite --community aeb5...6287 --list
# 7d1e... lobby epoch=0 created=1700000000000 channels=- joined=0/0 state=live
# private channels print by name; joined=current/cumulative

# Re-seal a link at the current epoch. The URL does not change, so a link
# already shared keeps working after a Refounding (CORD-06 §3).
concord-cli invite --community aeb5...6287 --refresh 7d1e...

# Tombstone a link. By default the keys of the private channels it vended are
# rotated too, so copies already extracted from the bundle stop opening new
# messages. Other live links that vend a rotated channel are re-sealed with the
# new key (printed as "refreshed"). A Severing Refounding retires links
# automatically.
concord-cli invite --community aeb5...6287 --revoke 7d1e...
# revoked: 7d1e...
# rotated: 1f2c...9ab1 epoch=2
# refreshed: 5a9b...

# --rotate=false keeps the current channel keys (for example when the link
# never left your control and rotating would only churn the membership).
concord-cli invite --community aeb5...6287 --revoke 7d1e... --rotate=false
```

A rotation can be skipped when the revoker lacks `MANAGE_CHANNELS`, no longer
holds the channel key, or the channel was deleted; the link is still revoked
and the command prints `not rotated: <id>: <reason>` so you can retry with
`channel-rekey`.

If the local Invite List was lost, the account's Registry can still name signers
whose token is gone. `--list` prints them, and `--forget` removes one from the
Registry so it no longer keeps the Community Public:

```sh
concord-cli invite --community aeb5...6287 --forget 5a9b...
# forgot: 5a9b...
```

The bundle itself cannot be revoked without its signer secret; a severing
Refounding or channel-key rotation is what retires its keys.

An expired link still appears in `--list` with `state=expired`, and its signer
stays in the Registry, so the Community keeps reading as Public after the link
has stopped accepting joins. `--prune` retires every expired link for the
Community: it tombstones the token, drops the local entry, removes the signer
from the Registry, and deletes any Discover listing the link carried. It is a
manual step, so the creator can inspect the expired link first.

```sh
concord-cli invite --community aeb5...6287 --prune
# pruned: 7d1e...
```

### `join`

Join a community. The preferred form resolves a shareable invite link: the CLI
fetches the encrypted bundle from the relay hints carried by the link and
unlocks it with the fragment token (CORD-05 §2). Prints the community id and
publishes the Guestbook Join.

```sh
concord-cli --relay wss://relay.ditto.pub join --link https://armada.buzz/invite/naddr1...#AQ...
# aeb5...6287
```

A bare locator and fragment work too, as does the offline
`--bundle-file`/`--token` pair when the bundle arrives out of band:

```sh
concord-cli --relay wss://relay.example join --locator naddr1... --fragment AQ...
concord-cli --relay wss://relay.example join --bundle-file bundle.json --token 9f2c...01ab
```

Requires `--relay` (or `--offline` for the bundle-file path) so the Join
reaches the community.

### `discover`

List public Concord communities from Armada's Discover directory: kind-3314
announcements carrying invite links, newest first. With resolution on (the
default) each link's encrypted bundle (kind 33301) is fetched and decrypted, so
the community's name and owner are shown; revoked links are dropped.

```sh
concord-cli --relay wss://relay.ditto.pub discover
# <link-signer>  <community-id>  <owner>  <name>  <link>
concord-cli discover --no-resolve            # links only, no bundle fetches
concord-cli discover --limit 200 --json      # machine-readable array
```

Each line is tab-separated: link signer, community id, owner, name, and the
shareable invite link. Unresolved fields print `-`; pass the link to `join`:

```sh
concord-cli --relay wss://relay.ditto.pub join --link '<link from discover>'
```

`--publish` lists a community by posting one of its shareable links as a
kind-3314 announcement; `--unlist` removes one of your own announcements with
a NIP-09 deletion (the JSON output carries each `eventId`).

```sh
concord-cli --relay wss://relay.ditto.pub discover --publish '<naddr>#<fragment>'
# event: 5f3c...9ab1
concord-cli --relay wss://relay.ditto.pub discover --unlist 5f3c...9ab1
# unlisted: 5f3c...9ab1
```

Without an explicit `--relay`, `discover` defaults to the CORD stock relays
(`wss://jskitty.com/nostr`, `wss://asia.vectorapp.io/nostr`,
`wss://relay.ditto.pub`, `wss://relay.dreamith.to`), mirroring Armada's
built-in app relays. Unlike Armada, it applies no author allow-list: every
standing listing is shown.

## Typical workflows

### Create a community (online)

```sh
export CONCORD_SECRET=$(concord-cli keygen | sed -n 's/^secret: //p')
concord-cli --relay wss://relay.dreamith.to create --name "Example"
concord-cli --relay wss://relay.dreamith.to listen --community <id>
```

### Try it offline (no relays)

```sh
export CONCORD_SECRET=$(concord-cli keygen | sed -n 's/^secret: //p')
CID=$(concord-cli --offline --store ./me.db create --name "Local only")
CH=$(concord-cli --offline --store ./me.db channels --community "$CID" | awk '{print $1; exit}')
concord-cli --offline --store ./me.db send      --community "$CID" --channel "$CH" --text hello
concord-cli --offline --store ./me.db communities
```

## Notes and limitations

- The CLI is intentionally thin. Role, grant, banlist, and kick
  administration are exposed as `role-create`/`role-update`/`roles`/`grant`/
  `ban`/`kick` over the same `client.Session` API a GUI would use.
- Relays used by Concord clients are commonly NIP-42 authenticated and do not
  enforce NIP-59 `p`-tag inspection; pass them explicitly with `--relay`
  (`wss://relay.dreamith.to`, `wss://relay.ditto.pub`, …). The CLI answers
  NIP-42 challenges with the account key.
- Interoperability with Armada is live-verified in both directions (join via a
  shared link, read/write `general`); offline fixtures are checked in
  [`internal/interop`](../../internal/interop). Vector/Amethyst are not yet
  live-verified.
