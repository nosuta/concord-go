// EntryPoint and Close are owned by the application. godash creates a no-op
// default only when this file is missing, so edit it freely.
//
// This file wires the Concord engine (client.Client) to the frontend: it
// opens the database godash hands to EntryPoint, restores the persisted
// local accounts, and builds the relay pool and client on demand. It owns
// process-level state only; every protocol operation stays in client.Client.

package rpc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/store/sqlitestore"
	"github.com/nosuta/concord-go/pkg/wire"
	godashrpc "github.com/nosuta/godash/v2/rpc"
	"github.com/nosuta/nostr"
)

// init registers the long-lived server streams. godash otherwise bounds every
// RPC with a short unary deadline, which cancels a subscription mid-stream
// (GUI-34).
func init() {
	godashrpc.RegisterStreamingPath("/pb.EventService/Subscribe")
	godashrpc.RegisterStreamingPath("/pb.VoiceService/Presence")
}

const (
	// accountIndexKey stores the ordered JSON list of local account pubkeys.
	accountIndexKey = "concord/gui/account-index"
	// secretKeyPrefix stores one AEAD-sealed secret per account, keyed by
	// hex pubkey. Secrets never leave the Go side.
	secretKeyPrefix = "concord/gui/secret/"
	// settingsKey stores the app settings JSON blob.
	settingsKey = "concord/gui/settings"
	// settingsSchemaVersion is bumped when persisted settings need a one-time
	// migration on load. Version 1 clears the relay edit timestamps that the
	// onboarding bootstrap used to stamp (see loadSettings).
	settingsSchemaVersion = 1
	// externalAccountsKey stores the pubkeys of external (NIP-07) accounts, so
	// they reappear on restart and re-sign through the extension.
	externalAccountsKey = "concord/gui/external-accounts"
	// bunkerAccountsKey stores NIP-46 remote-signer accounts (bunker:// URIs and
	// their sealed device keys), so they reappear on restart and sign through
	// the signer without ever holding the account secret.
	bunkerAccountsKey = "concord/gui/bunker-accounts"
	// readMarkersKey stores the per-channel last-read timestamps (unix ms) the
	// UI uses for unread badges.
	readMarkersKey = "concord/gui/read-markers"
	// threadSubsKey stores the followed threads (and their per-thread read
	// markers), so the channel list can show them across restarts.
	threadSubsKey = "concord/gui/thread-subscriptions"
	// systemReadKey stores the newest bundled release version the user has seen,
	// so the Inbox system row is unread when a new version ships.
	systemReadKey = "concord/gui/system-read"
	// lastViewKey stores the community/channel the user last had open, so the
	// shell can restore it on launch (GUI-32).
	lastViewKey = "concord/gui/last-view"
	// activeAccountKey stores the pubkey of the account the user last had
	// active, so a reload restores it instead of jumping to the first account.
	activeAccountKey = "concord/gui/active-account"
)

// discoveryRelays is the best-effort set the engine falls back to when an
// account's advertised NIP-65 (kind 10002) / NIP-17 (kind 10050) relay lists
// are not on its configured relays. It unions the Concord/Armada stock relays
// (the app's own ecosystem, so no third party sees the account key in the
// common case) with public relay-list indexers for accounts published
// elsewhere. The engine queries it only on a miss and only for the account's
// own relay-list lookup; community and DM traffic never targets it.
var discoveryRelays = mergeRelaySets(
	invite.StockRelays,
	[]string{
		"wss://purplepag.es",
		"wss://relay.nostr.band",
		"wss://relay.damus.io",
		"wss://nos.lol",
	},
)

// accountLeaveTimeout bounds the best-effort Community List tombstone publish
// when deleting an account, so deletion cannot hang on unreachable relays.
const accountLeaveTimeout = 8 * time.Second

// sessionSyncTimeout bounds the background sync that ChannelService.List
// triggers when a session has no folded channels yet.
const sessionSyncTimeout = 30 * time.Second

// warmupTimeout bounds the best-effort login warm-up that sweeps and folds
// every membership's state planes and pulls each channel's newest page, so a
// fresh device's first open paints from the store. It runs in the background;
// an engine rebuild or Close cancels it earlier through runCtx.
const warmupTimeout = 60 * time.Second

// sessionAutoSyncInterval bounds how often an empty ChannelService.List may
// start that recovery sync for one community. Without it, an empty channel list
// and the Sync event it produces form a feedback loop: List starts a sync, the
// sync emits Sync, the UI reloads on Sync, the list is still empty, List starts
// another sync. On Web the storm saturates the single RPC channel and the app
// appears frozen (GUI-27). The UI's own empty-list retry still runs, but this
// cooldown keeps each retry from firing a fresh sync.
const sessionAutoSyncInterval = 20 * time.Second

// railReconcileInterval bounds how often a snapshot-served CommunityService.List
// starts the background fold that recomputes the rail snapshot. It keeps the
// reload-after-change loop (List -> reconcile -> Ready -> List) bounded.
const railReconcileInterval = 3 * time.Second

// communityListSyncInterval bounds how often a second Community List fetch may
// follow a successful one. Adopted memberships rarely change mid-session, but
// each ReadyEvent reload triggers a List call, which would otherwise fan out
// another multi-relay sync on Web.
const communityListSyncInterval = 30 * time.Second

// railReconcileTimeout bounds one background rail fold so a large account cannot
// leave the reconcile goroutine running forever.
const railReconcileTimeout = 30 * time.Second

// metadataSyncInterval bounds how often CommunityService.List starts a
// background state sync to fold a community's CORD-02 §6 metadata. An unopened
// community never gets a Run (GUI-27 (A)), so without this its icon pointer
// stays absent from the rail until the user opens it; a folded metadata edition
// then emits an Edition event and the rail reloads (GUI-47). The cooldown keeps
// repeated rail reloads from stacking syncs; a community that genuinely has no
// icon is simply re-checked at most once per interval.
const metadataSyncInterval = 60 * time.Second

// relayListPublishTimeout bounds the best-effort publish of the account's
// NIP-65/NIP-17 relay lists after a settings change.
const relayListPublishTimeout = 10 * time.Second

// relayListSyncTimeout bounds the startup sync of the account's advertised
// relay lists.
const relayListSyncTimeout = 15 * time.Second

// relayCooldownTTL is how long a relay that failed to connect is skipped.
//
// Cooldowns are cleared at startup (a restart is the user's recovery action),
// so this only bounds an in-session wait. The pool cannot forget a cooldown on
// demand, so the offline banner's Reconnect cannot redial a cooling relay: keep
// the window short (the fork's own default) so the banner's countdown is a
// minute at most and the automatic Run resubscribe recovers soon after it ends.
const relayCooldownTTL = 60 * time.Second

// relayCooldownsKey persists relay connect-failure cooldowns across runs.
const relayCooldownsKey = "concord/gui/relay-cooldowns"

// settingsData is the persisted app preference set.
type settingsData struct {
	// Relays is the Outbox (NIP-65 write) relay set: where the app publishes,
	// and the default for communities that advertise none.
	Relays []string `json:"relays"`
	// InboxRelays is the Inbox (NIP-65 read) relay set: where the app listens
	// for general events (community/invite/system/mention planes). Empty falls
	// back to Relays.
	InboxRelays []string `json:"inbox_relays"`
	// DmRelays is the DM (NIP-17 kind 10050) relay set: where direct messages
	// are read from. DM reads only from this set. Empty falls back to
	// InboxRelays. The DM plane itself is not implemented yet; this is
	// persisted so the intent is captured.
	DmRelays []string `json:"dm_relays"`
	// RelaysUpdatedAt is the unix-millisecond time the Outbox/Inbox (NIP-65
	// kind 10002) lists were last changed locally. A kind-10002 fetched from a
	// relay newer than this wins, so devices converge on the newest edit.
	RelaysUpdatedAt int64 `json:"relays_updated_at,omitempty"`
	// DmRelaysUpdatedAt is the same for the DM (NIP-17 kind 10050) list.
	DmRelaysUpdatedAt int64  `json:"dm_relays_updated_at,omitempty"`
	Theme             string `json:"theme"`
	Locale            string `json:"locale"`
	// Broker is the SFU broker origin used to join CORD-07 calls (GUI-35).
	Broker string `json:"broker"`
	// BlossomServers is the ordered set of Blossom servers media uploads go to.
	BlossomServers []string `json:"blossom_servers,omitempty"`
	// InviteLinkBase is the base URL used to mint shareable invite links
	// (<base>/invite/<naddr>#<fragment>). Empty means the frontend derives the
	// serving origin on Web and falls back to the bare link on native.
	InviteLinkBase string `json:"invite_link_base,omitempty"`
	// Version is the settings schema version, bumped for one-time migrations.
	Version int `json:"version,omitempty"`
}

// lastViewData is the community/channel the user last had open. Channel is
// empty when the last view was a community with no selected channel.
type lastViewData struct {
	Community string `json:"community"`
	Channel   string `json:"channel"`
}

// normalizeLocale coerces an unknown locale to "system" so the frontend never
// receives a value it cannot map to a supported locale.
func normalizeLocale(locale string) string {
	switch locale {
	case "en", "ja":
		return locale
	default:
		return "system"
	}
}

// app holds the process-level state shared by every RPC handler.
// sessionViewState is the lock-free snapshot session() reads: the current engine
// and active account. It is immutable once published.
type sessionViewState struct {
	engine *client.Client
	active nostr.PubKey
}

type app struct {
	mu sync.Mutex

	raw   *sql.DB
	store store.Store
	aek   []byte // 32-byte AES-256-GCM key derived from the app encryption key

	secrets map[nostr.PubKey]nostr.SecretKey
	// externals holds web-only NIP-07 accounts. They have no secret: signing
	// goes back to Dart through Nip07ReverseService.
	externals map[nostr.PubKey]struct{}
	// bunkers holds NIP-46 remote-signer accounts. Signing and NIP-44 go to the
	// signer over its relays; the account secret stays there.
	bunkers map[nostr.PubKey]bunkerAccount
	active  nostr.PubKey
	// authSigner signs NIP-42 AUTH challenges for the relay pool. It is a
	// stable wrapper that resolves the active account at call time, so
	// switching to a NIP-07 account does not require rebuilding the pool
	// (AUTH_TODO). authMu guards it independently of a.mu because the pool's
	// AUTH handler runs on relay goroutines.
	authMu     sync.RWMutex
	authSigner nostr.Signer
	relays     []string
	// settings is the persisted preference set; relays mirrors settings.Relays
	// for the engine's convenience.
	settings settingsData
	// readMarkers maps "community/channel" to the newest message millisecond
	// timestamp the user has seen, for unread badges.
	readMarkers map[string]uint64
	// threadSubs is the followed-thread set, keyed by
	// "community/channel/root", each carrying its own read marker.
	threadSubs map[string]threadSubscription
	// lastView is the community/channel the shell should restore on launch
	// (GUI-32).
	lastView lastViewData
	// invites keeps the link signer of every invite created this run, keyed by
	// its pubkey hex, so Revoke can find it without exposing the secret.
	invites map[string]nostr.SecretKey

	engine *client.Client
	// sessionView is a lock-free snapshot of the engine and active account, so
	// the hot read handlers resolve a session without taking a.mu (RPC_TODO R7).
	// It is published under a.mu whenever the engine is built/closed or the
	// active account changes; SessionFor validates the cached session, so a
	// session that was closed still misses and the locked path runs.
	sessionView atomic.Pointer[sessionViewState]
	pool        *nostr.Pool
	ready       bool
	// runCtx is the parent context of every per-session Run loop; runCancel
	// stops them all on Close. runs maps each active session to its loop so
	// Stop can cancel one community without disturbing the others.
	runCtx    context.Context
	runCancel context.CancelFunc
	runs      map[sessionRunKey]*sessionRun
	// dmRuns tracks each account's DM (NIP-17) subscription loop, one per
	// account, so Close can wait for them and a rebuild can restart them.
	dmRuns map[nostr.PubKey]*sessionRun
	// calls tracks the CORD-07 presence heartbeat per (account, community,
	// channel). Media never flows through here.
	calls map[callKey]*callRun
	// syncingCommunityList guards the best-effort background Community List
	// sync that CommunityService.List kicks off, so repeated home-screen loads
	// do not stack syncs. communityListSyncDone lets Close wait for the loop.
	syncingCommunityList  bool
	communityListSyncDone chan struct{}
	// communityListSyncedAt/Engine throttle repeat fetches once memberships
	// are already adopted. The guard deliberately ignores a cold first sweep
	// (0 events), so a fresh login still retries until the list is found.
	communityListSyncedAt     time.Time
	communityListSyncedEngine *client.Client
	// communityListSettled records, per account, the engine whose Community
	// List fetch has already finished. Until an account is settled an empty
	// rail is not proof that it belongs to no community: on a fresh store the
	// first List returns before the background fetch adopts the memberships.
	// CommunityService.List reports that state as Pending so the frontend keeps
	// its startup spinner instead of flashing the empty state.
	communityListSettled map[nostr.PubKey]*client.Client
	// syncingRelayLists guards the startup sync of the account's advertised
	// NIP-65 (kind 10002) and NIP-17 (kind 10050) relay lists; relayListSyncDone
	// lets Close wait for it.
	syncingRelayLists bool
	relayListSyncDone chan struct{}
	// syncingSessions guards the per-community background sync that
	// ChannelService.List kicks off when a session has no folded channels yet.
	syncingSessions map[[32]byte]bool
	// sessionAutoSyncedAt records when that recovery sync last started per
	// community, so repeated empty List calls cannot start a new sync each time
	// and spin the frontend into an RPC storm (GUI-27).
	sessionAutoSyncedAt map[[32]byte]time.Time
	// warmingUp guards the best-effort login warm-up (P2-A), so a burst of
	// rebuilds does not stack sweeps. It shares runCtx, so Close cancels it.
	warmingUp bool
	// metadataQueue holds communities waiting for the single metadata sync
	// worker, and metadataQueued marks them so an id is never enqueued twice.
	// metadataSyncedAt records when that sync last started per community (GUI-47).
	metadataQueue    [][32]byte
	metadataQueued   map[[32]byte]bool
	metadataSyncing  bool
	metadataSyncDone chan struct{}
	metadataSyncedAt map[[32]byte]time.Time
	// railSyncing/railSyncedAt guard the background rail reconcile that follows
	// a snapshot-served List, so repeated home-screen loads do not stack folds.
	railSyncing  map[nostr.PubKey]bool
	railSyncedAt map[nostr.PubKey]time.Time
	// bgWG tracks in-flight best-effort background goroutines that touch state
	// after the engine is closed (rail reconcile, warm-up, per-session sync), so
	// Close waits for them before releasing the store. Without it a late
	// goroutine can touch state after Close — a data race in tests that reset
	// the global state.
	bgWG sync.WaitGroup
	// unreadProbeDone closes when the unread tail probe loop stops, so Close can
	// wait for it before releasing the store.
	unreadProbeDone chan struct{}
	// channelSyncing/channelSyncedAt guard the background channel-list reconcile
	// per account+community, mirroring the rail.
	channelSyncing  map[string]bool
	channelSyncedAt map[string]time.Time
}

// sessionRunKey identifies one running session loop.
type sessionRunKey struct {
	account   nostr.PubKey
	community [32]byte
}

// sessionRun tracks one session's Run loop: cancel stops it, done reports that
// it has fully unwound (so a restart cannot race the engine's running guard).
type sessionRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// callKey identifies one active presence heartbeat.
type callKey struct {
	account   nostr.PubKey
	community [32]byte
	channel   [32]byte
}

// callRun tracks one presence heartbeat goroutine.
type callRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// bunkerAccount is one persisted NIP-46 remote-signer account. ClientKey is the
// throwaway key this device uses with the signer; both it and the connect
// Secret are sealed at rest and re-used on restart so the signer keeps
// recognizing this device.
type bunkerAccount struct {
	URI       string
	Target    nostr.PubKey
	Relays    []string
	Secret    string
	ClientKey nostr.SecretKey
}

var state app

// Database-open seams: openDatabase is defined per target (see open_js.go /
// open_native.go), migrateStore is the sqlitestore schema migration, and tests
// override both to exercise the retry/recover path without a real driver.
var (
	migrateStore = sqlitestore.OpenDB
	// openRetryDelay is the base backoff between open attempts.
	openRetryDelay = 300 * time.Millisecond
)

// nonClosingStore forwards to the real store but ignores Close, so building
// and rebuilding the engine never closes the application's database. The
// process closes it in Close instead.
type nonClosingStore struct{ store.Store }

func (nonClosingStore) Close() error { return nil }

// errAppStorageBusy reports that the browser's OPFS database is held by another
// context (another tab, a Worker left behind by a hot restart, or a handle a
// devtools "clear site data" left in the browser process). Only the user can
// release it, so the startup screen shows this message instead of the raw
// SQLite error.
var errAppStorageBusy = errors.New(
	"the local database is in use by another window or a previous session. " +
		"Close other tabs and reload the page; if that does not help, quit the " +
		"browser completely and open the app again")

// openAppStore opens and migrates the application database, retrying a failed
// open and turning a driver panic into an error.
//
// On Web the SQLite OPFS VFS holds a synchronous access handle for the
// database's lifetime. A browser reload can race the previous page's release of
// that handle — Chromium keeps a stale OPFS lock after reload in some cases
// (crbug.com/453704691) — which surfaces as an OPFS InvalidStateError and
// SQLITE_IOERR. go-wasmsqlite raises that from `Open` as a syscall/js panic,
// not an error, so an unguarded open would kill the worker before the UI can
// even show a failure. The retry gives a transient stale lock time to clear; a
// lock that never clears returns an error the startup screen renders.
func openAppStore(databasePath string) (*sql.DB, *sqlitestore.Store, error) {
	// One attempt can already spend ~4.5s inside the OPFS VFS: its async proxy
	// retries createSyncAccessHandle() six times (150ms idle wait, growing) before
	// reporting the conflict. Two attempts therefore cover the transient window
	// this retry exists for while keeping a permanent conflict to ~9s, so the
	// startup screen reports it instead of a spinner that looks like a hang.
	const attempts = 2
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		raw, st, err := tryOpenAppStore(databasePath)
		if err == nil {
			return raw, st, nil
		}
		lastErr = err
		if attempt < attempts {
			time.Sleep(openRetryDelay)
		}
	}
	if isStorageBusy(lastErr) {
		return nil, nil, fmt.Errorf("%w (%v)", errAppStorageBusy, lastErr)
	}
	return nil, nil, lastErr
}

// isStorageBusy reports whether err is the OPFS access-handle conflict the
// browser only clears when the holding context goes away. The driver surfaces it
// as SQLITE_BUSY (the OPFS proxy maps NoModificationAllowedError to it), and the
// async proxy's own message names the access handles.
func isStorageBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "Access Handles cannot be created") ||
		strings.Contains(msg, "database is locked")
}

// tryOpenAppStore performs one open+migrate attempt, converting the Web SQLite
// driver's panic into an error.
func tryOpenAppStore(databasePath string) (raw *sql.DB, st *sqlitestore.Store, err error) {
	defer func() {
		if r := recover(); r != nil {
			if raw != nil {
				_ = raw.Close()
			}
			raw, st = nil, nil
			err = fmt.Errorf("open database: %v", r)
		}
	}()
	raw, err = openDatabase(databasePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open database: %w", err)
	}
	if err := configureDatabase(raw); err != nil {
		_ = raw.Close()
		return nil, nil, fmt.Errorf("configure database: %w", err)
	}
	st, err = migrateStore(raw)
	if err != nil {
		_ = raw.Close()
		return nil, nil, fmt.Errorf("init database: %w", err)
	}
	return raw, st, nil
}

// EntryPoint is called once when the native library / web worker starts. It
// receives the per-platform database path and the app encryption key.
func EntryPoint(databasePath, appEncryptionKey string) error {
	key, err := deriveKey(appEncryptionKey)
	if err != nil {
		return fmt.Errorf("app encryption key: %w", err)
	}
	raw, st, err := openAppStore(databasePath)
	if err != nil {
		return err
	}
	secrets, ordered, err := loadAccounts(context.Background(), st, key)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load accounts: %w", err)
	}
	settings, err := loadSettings(context.Background(), st)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load settings: %w", err)
	}
	externals, err := loadExternals(context.Background(), st)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load external accounts: %w", err)
	}
	bunkers, err := loadBunkers(context.Background(), st, key)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load bunker accounts: %w", err)
	}
	readMarkers, err := loadReadMarkers(context.Background(), st)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load read markers: %w", err)
	}
	threadSubs, err := loadThreadSubs(context.Background(), st)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load thread subscriptions: %w", err)
	}
	lastView, err := loadLastView(context.Background(), st)
	if err != nil {
		_ = st.Close()
		return fmt.Errorf("load last view: %w", err)
	}

	state.mu.Lock()
	state.raw = raw
	state.store = st
	state.aek = key
	state.secrets = secrets
	state.externals = externals
	state.bunkers = bunkers
	state.readMarkers = readMarkers
	state.threadSubs = threadSubs
	state.lastView = lastView
	state.settings = settings
	state.relays = settings.Relays
	state.invites = map[string]nostr.SecretKey{}
	// Restore the account the user last had active so a reload does not jump
	// back to the first account (chooseActiveAccount falls back when the
	// preference is gone).
	state.active = chooseActiveAccount(loadActiveAccount(context.Background(), st), ordered, secrets, externals, bunkers)
	state.ready = true
	state.mu.Unlock()
	return nil
}

// chooseActiveAccount picks the startup active account: the persisted
// preference when it is still registered, otherwise the first local account,
// then the first external or bunker account (mirroring the account list order).
func chooseActiveAccount(
	pref nostr.PubKey,
	ordered []nostr.PubKey,
	secrets map[nostr.PubKey]nostr.SecretKey,
	externals map[nostr.PubKey]struct{},
	bunkers map[nostr.PubKey]bunkerAccount,
) nostr.PubKey {
	if pref != (nostr.PubKey{}) {
		if _, ok := secrets[pref]; ok {
			return pref
		}
		if _, ok := externals[pref]; ok {
			return pref
		}
		if _, ok := bunkers[pref]; ok {
			return pref
		}
	}
	if len(ordered) > 0 {
		return ordered[0]
	}
	for pk := range externals {
		return pk
	}
	for pk := range bunkers {
		return pk
	}
	return nostr.PubKey{}
}

// Close is called when the runtime shuts down. It tears down the engine, the
// relay pool, and the database. It waits for every Run/presence loop to unwind
// so no goroutine outlives the process-level state.
func Close() {
	state.mu.Lock()
	var done []chan struct{}
	for _, run := range state.runs {
		done = append(done, run.done)
	}
	for _, call := range state.calls {
		done = append(done, call.done)
	}
	for _, run := range state.dmRuns {
		done = append(done, run.done)
	}
	if state.communityListSyncDone != nil {
		done = append(done, state.communityListSyncDone)
	}
	if state.unreadProbeDone != nil {
		done = append(done, state.unreadProbeDone)
	}
	if state.metadataSyncDone != nil {
		done = append(done, state.metadataSyncDone)
	}
	if state.relayListSyncDone != nil {
		done = append(done, state.relayListSyncDone)
	}
	state.closeEngineLocked()
	st := state.store
	state.ready = false
	state.mu.Unlock()

	// Wait outside the lock: each loop's deferred cleanup re-acquires state.mu.
	for _, ch := range done {
		<-ch
	}
	// Background best-effort goroutines (rail reconcile, warm-up, session sync)
	// are tracked separately: they touch state after the engine is closed, so
	// Close must wait for them before releasing the store.
	state.bgWG.Wait()

	if st != nil {
		_ = st.Close()
	}
}

// --- engine lifecycle ---------------------------------------------------

// initialize records the relay set and brings the engine online. It returns
// the account list and the active account. The engine is built once and stays
// stable so event-bus subscriptions remain valid; adding accounts later
// reuses it rather than replacing it.
func (a *app) initialize(ctx context.Context, relays []string) ([]string, string, settingsData, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return nil, "", settingsData{}, errors.New("concord gui: not initialized")
	}
	// On first run adopt the requested defaults; afterwards the persisted set
	// wins so the settings screen is authoritative.
	if len(a.settings.Relays) == 0 && len(relays) > 0 {
		a.settings.Relays = normalizeRelays(relays)
		if err := a.persistSettingsLocked(ctx); err != nil {
			return nil, "", settingsData{}, err
		}
	}
	a.relays = append([]string(nil), a.settings.Relays...)
	// Relay connect-failure cooldowns are persisted so a dead relay is not
	// re-dialled on every start, but a restart is exactly what a user does when
	// the client reports itself offline. Start each launch with a clean slate:
	// the warm dials run in the background, and a relay that still fails cools
	// down again.
	a.clearRelayCooldownsLocked(ctx)
	engine, err := a.ensureEngineLocked(ctx)
	if err != nil {
		return nil, "", settingsData{}, err
	}
	// Reconcile the local relay settings with the account's advertised NIP-65
	// (kind 10002) and NIP-17 (kind 10050) lists: the newest edit wins across
	// devices. It runs in the background so Initialize is not blocked on relays.
	if engine != nil && a.active != (nostr.PubKey{}) {
		a.startRelayListSyncLocked(engine, a.active)
	}
	return a.accountListLocked(), activeHex(a.active), a.settings, nil
}

// clearRelayCooldownsLocked drops the persisted relay connect-failure
// cooldowns so a restart retries every relay. Callers must hold a.mu.
func (a *app) clearRelayCooldownsLocked(ctx context.Context) {
	if a.store == nil {
		return
	}
	if err := a.store.PutBlob(ctx, relayCooldownsKey, []byte("{}")); err != nil {
		// Best effort: a stale cooldown only delays the next dial.
	}
}

// getSettings returns the persisted settings.
func (a *app) getSettings() settingsData {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settings
}

// getLastView returns the persisted last-opened community/channel.
func (a *app) getLastView() lastViewData {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastView
}

// setLastView records the community/channel the user now has open. An empty
// channel is allowed (a community is selected but no channel yet).
func (a *app) setLastView(ctx context.Context, community, channel string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	a.lastView = lastViewData{Community: community, Channel: channel}
	encoded, err := json.Marshal(a.lastView)
	if err != nil {
		return err
	}
	return a.store.PutBlob(ctx, lastViewKey, encoded)
}

// setSettings persists new settings and, when the relay set changed, rebuilds
// the engine so it takes effect.
// Rebuilding closes the current engine (and its event subscriptions); callers
// should change relays from a screen that holds no live stream. A relay-set
// edit is also published as the account's NIP-65 (kind 10002) and NIP-17
// (kind 10050) lists, in the background, so other devices converge.
func (a *app) setSettings(ctx context.Context, next settingsData) (settingsData, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return settingsData{}, errors.New("concord gui: not initialized")
	}
	normalized := settingsData{
		Relays:         normalizeRelays(next.Relays),
		InboxRelays:    normalizeRelays(next.InboxRelays),
		DmRelays:       normalizeRelays(next.DmRelays),
		Theme:          next.Theme,
		Locale:         normalizeLocale(next.Locale),
		Broker:         strings.TrimSpace(next.Broker),
		BlossomServers: normalizeBlossomServers(next.BlossomServers),
		Version:        settingsSchemaVersion,
	}
	inviteLinkBase, err := normalizeInviteLinkBase(next.InviteLinkBase)
	if err != nil {
		return settingsData{}, err
	}
	normalized.InviteLinkBase = inviteLinkBase
	relaysChanged := !equalStrings(normalized.Relays, a.settings.Relays) ||
		!equalStrings(normalized.InboxRelays, a.settings.InboxRelays)
	dmChanged := !equalStrings(normalized.DmRelays, a.settings.DmRelays)
	blossomChanged := !equalStrings(normalized.BlossomServers, a.settings.BlossomServers)
	// The updated-at timestamps mark when the *user* last edited the relay sets
	// on this device, and only a genuine edit may outrank the account's
	// advertised NIP-65/NIP-17 lists in the newest-wins reconciliation. The
	// onboarding bootstrap seeds the curated defaults *before* an account
	// exists; stamping "now" there would make an imported account's older, real
	// list lose the comparison and leave the defaults in place (and a later
	// save would publish them over the real list). So only stamp while an
	// account is active.
	now := time.Now().UnixMilli()
	userEdit := a.active != (nostr.PubKey{})
	normalized.RelaysUpdatedAt = a.settings.RelaysUpdatedAt
	if relaysChanged && userEdit {
		normalized.RelaysUpdatedAt = now
	}
	normalized.DmRelaysUpdatedAt = a.settings.DmRelaysUpdatedAt
	if dmChanged && userEdit {
		normalized.DmRelaysUpdatedAt = now
	}
	changed := relaysChanged || dmChanged || blossomChanged
	a.settings = normalized
	a.relays = append([]string(nil), normalized.Relays...)
	if err := a.persistSettingsLocked(ctx); err != nil {
		return settingsData{}, err
	}
	if changed && a.engine != nil {
		a.closeEngineLocked()
		if _, err := a.buildEngineLocked(ctx); err != nil {
			return settingsData{}, err
		}
	}
	if (relaysChanged || dmChanged) && a.engine != nil && a.active != (nostr.PubKey{}) {
		a.publishRelayListsLocked(a.engine, a.active, normalized, relaysChanged, dmChanged)
	}
	return a.settings, nil
}

// publishRelayListsLocked publishes the account's NIP-65 (kind 10002) and
// NIP-17 (kind 10050) relay lists in the background, best-effort.
// Callers must hold a.mu; the goroutines touch no app state.
func (a *app) publishRelayListsLocked(engine *client.Client, account nostr.PubKey, settings settingsData, relaysChanged, dmChanged bool) {
	if relaysChanged {
		inbox := append([]string(nil), settings.InboxRelays...)
		outbox := append([]string(nil), settings.Relays...)
		at := wire.Millis(settings.RelaysUpdatedAt)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), relayListPublishTimeout)
			defer cancel()
			_ = engine.PublishRelayList(ctx, account, inbox, outbox, at)
		}()
	}
	if dmChanged {
		dmRelays := append([]string(nil), settings.DmRelays...)
		at := wire.Millis(settings.DmRelaysUpdatedAt)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), relayListPublishTimeout)
			defer cancel()
			_ = engine.PublishDmRelayList(ctx, account, dmRelays, at)
		}()
	}
}

func (a *app) persistSettingsLocked(ctx context.Context) error {
	encoded, err := json.Marshal(a.settings)
	if err != nil {
		return err
	}
	return a.store.PutBlob(ctx, settingsKey, encoded)
}

func loadSettings(ctx context.Context, st store.Store) (settingsData, error) {
	raw, ok, err := st.Blob(ctx, settingsKey)
	if err != nil {
		return settingsData{}, err
	}
	if !ok {
		// First run: seed the default Blossom server so a new account can
		// attach media without configuring one.
		return settingsData{
			BlossomServers: defaultBlossomServers(),
			Version:        settingsSchemaVersion,
		}, nil
	}
	var settings settingsData
	if err := json.Unmarshal(raw, &settings); err != nil {
		return settingsData{}, fmt.Errorf("corrupt settings: %w", err)
	}
	settings.Relays = normalizeRelays(settings.Relays)
	settings.InboxRelays = normalizeRelays(settings.InboxRelays)
	settings.DmRelays = normalizeRelays(settings.DmRelays)
	settings.Locale = normalizeLocale(settings.Locale)
	settings.Broker = strings.TrimSpace(settings.Broker)
	settings.InviteLinkBase, _ = normalizeInviteLinkBase(settings.InviteLinkBase)
	settings.BlossomServers = normalizeBlossomServers(settings.BlossomServers)
	if len(settings.BlossomServers) == 0 {
		// An install from before the Blossom feature (or one whose list was
		// emptied) falls back to the default server.
		settings.BlossomServers = defaultBlossomServers()
	}
	if settings.Version < settingsSchemaVersion {
		// One-time migration (see settingsSchemaVersion): the onboarding
		// bootstrap used to stamp "now" as the relay edit time before an
		// account existed, so an imported account's older, real NIP-65/NIP-17
		// lists lost the newest-wins comparison and the defaults stuck. Clear
		// the timestamps so the next sync adopts the real lists; a genuine
		// later edit stamps them again.
		settings.RelaysUpdatedAt = 0
		settings.DmRelaysUpdatedAt = 0
		settings.Version = settingsSchemaVersion
		encoded, err := json.Marshal(settings)
		if err != nil {
			return settingsData{}, err
		}
		if err := st.PutBlob(ctx, settingsKey, encoded); err != nil {
			return settingsData{}, err
		}
	}
	return settings, nil
}

// defaultBlossomServer is the Blossom server a fresh install uploads media to
// before the user configures one. The settings screen can still change it.
const defaultBlossomServer = "https://blossom.ditto.pub"

func defaultBlossomServers() []string {
	return []string{defaultBlossomServer}
}

// normalizeInviteLinkBase trims a configured invite-link base and requires an
// absolute http(s) URL, so a typo cannot mint share links nobody can open. An
// empty value is allowed: the frontend then derives the serving origin on Web
// and falls back to the bare link on native.
func normalizeInviteLinkBase(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("concord gui: invalid invite link base: %q", raw)
	}
	return raw, nil
}

func normalizeBlossomServers(servers []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		s = strings.TrimRight(strings.TrimSpace(s), "/")
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// loadLastView reads the persisted last-opened community/channel. A corrupt
// blob yields the zero value: the shell falls back to the first community.
func loadLastView(ctx context.Context, st store.Store) (lastViewData, error) {
	raw, ok, err := st.Blob(ctx, lastViewKey)
	if err != nil || !ok {
		return lastViewData{}, err
	}
	var view lastViewData
	if err := json.Unmarshal(raw, &view); err != nil {
		return lastViewData{}, nil
	}
	return view, nil
}

// loadExternals reads the persisted NIP-07 pubkeys. A corrupt blob yields an
// empty set: external accounts are recoverable by logging in again.
func loadExternals(ctx context.Context, st store.Store) (map[nostr.PubKey]struct{}, error) {
	out := map[nostr.PubKey]struct{}{}
	raw, ok, err := st.Blob(ctx, externalAccountsKey)
	if err != nil || !ok {
		return out, err
	}
	var pubkeys []string
	if err := json.Unmarshal(raw, &pubkeys); err != nil {
		return out, nil
	}
	for _, hexKey := range pubkeys {
		pk, err := nostr.PubKeyFromHex(hexKey)
		if err != nil {
			continue
		}
		out[pk] = struct{}{}
	}
	return out, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// readMarkerKey names one channel's read marker. Communities are account
// specific, so community id + channel id is a stable key.
func readMarkerKey(community, channel string) string {
	return community + "/" + channel
}

// communityReadKey names a community's own read marker. It is set when the
// community is opened, so a community that was never opened here (a fresh
// install, or one restored from the Community List) counts as unread even
// before any message is stored locally. "*" cannot collide with a 64-hex
// channel id.
func communityReadKey(community string) string {
	return community + "/*"
}

// markCommunityRead records that a community has been opened and persists the
// marker set. It is idempotent: an existing marker is kept, since it only gates
// the never-opened case.
func (a *app) markCommunityRead(ctx context.Context, community string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	key := communityReadKey(community)
	if a.readMarkers == nil {
		a.readMarkers = map[string]uint64{}
	}
	if a.readMarkers[key] != 0 {
		return nil
	}
	a.readMarkers[key] = 1
	encoded, err := json.Marshal(a.readMarkers)
	if err != nil {
		return err
	}
	// The community's unread flag changed, so drop the cached rail.
	a.invalidateRailSnapshotLocked(ctx)
	return a.store.PutBlob(ctx, readMarkersKey, encoded)
}

// loadReadMarkers reads the persisted per-channel read timestamps. A corrupt
// blob yields an empty set: markers are recoverable by reopening channels.
func loadReadMarkers(ctx context.Context, st store.Store) (map[string]uint64, error) {
	out := map[string]uint64{}
	raw, ok, err := st.Blob(ctx, readMarkersKey)
	if err != nil || !ok {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]uint64{}, nil
	}
	return out, nil
}

// readMarkersSnapshot returns a copy of the persisted read markers.
func (a *app) readMarkersSnapshot() map[string]uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]uint64, len(a.readMarkers))
	for key, at := range a.readMarkers {
		out[key] = at
	}
	return out
}

// threadSubscription is one persisted followed thread. The breadcrumb fields let
// the channel list render and reopen it without loading the root message.
type threadSubscription struct {
	Community  string `json:"community"`
	Channel    string `json:"channel"`
	Root       string `json:"root"`
	RootAuthor string `json:"root_author"`
	Title      string `json:"title"`
	RootAt     uint64 `json:"root_at"`
	ReadAt     uint64 `json:"read_at"`
}

// threadSubKey names one followed thread. Communities are account specific, so
// community + channel + root is a stable key.
func threadSubKey(community, channel, root string) string {
	return community + "/" + channel + "/" + root
}

// loadThreadSubs reads the persisted followed threads. A corrupt blob yields an
// empty set: subscriptions are recoverable by re-following.
func loadThreadSubs(ctx context.Context, st store.Store) (map[string]threadSubscription, error) {
	out := map[string]threadSubscription{}
	raw, ok, err := st.Blob(ctx, threadSubsKey)
	if err != nil || !ok {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]threadSubscription{}, nil
	}
	return out, nil
}

// threadSubsSnapshot returns a copy of the persisted followed threads.
func (a *app) threadSubsSnapshot() map[string]threadSubscription {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]threadSubscription, len(a.threadSubs))
	for key, sub := range a.threadSubs {
		out[key] = sub
	}
	return out
}

// persistThreadSubsLocked writes the followed-thread set. Callers hold a.mu.
func (a *app) persistThreadSubsLocked(ctx context.Context) error {
	encoded, err := json.Marshal(a.threadSubs)
	if err != nil {
		return err
	}
	return a.store.PutBlob(ctx, threadSubsKey, encoded)
}

// subscribeThread adds or refreshes a followed thread. An existing read marker
// is preserved (unless the new record carries one), so re-subscribing does not
// un-read the thread.
func (a *app) subscribeThread(ctx context.Context, sub threadSubscription) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	if a.threadSubs == nil {
		a.threadSubs = map[string]threadSubscription{}
	}
	key := threadSubKey(sub.Community, sub.Channel, sub.Root)
	if existing, ok := a.threadSubs[key]; ok && sub.ReadAt == 0 {
		sub.ReadAt = existing.ReadAt
	}
	a.threadSubs[key] = sub
	return a.persistThreadSubsLocked(ctx)
}

// unsubscribeThread removes a followed thread.
func (a *app) unsubscribeThread(ctx context.Context, community, channel, root string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	delete(a.threadSubs, threadSubKey(community, channel, root))
	return a.persistThreadSubsLocked(ctx)
}

// setThreadReadMarker advances one followed thread's read marker. It only moves
// forward, so an out-of-order update cannot un-read replies.
func (a *app) setThreadReadMarker(ctx context.Context, community, channel, root string, at uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	key := threadSubKey(community, channel, root)
	sub, ok := a.threadSubs[key]
	if !ok || at <= sub.ReadAt {
		return nil
	}
	sub.ReadAt = at
	a.threadSubs[key] = sub
	return a.persistThreadSubsLocked(ctx)
}

// getSystemReadVersion returns the newest bundled release version the user has
// seen, or "" when none has been recorded.
func (a *app) getSystemReadVersion(ctx context.Context) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready || a.store == nil {
		return ""
	}
	raw, ok, err := a.store.Blob(ctx, systemReadKey)
	if err != nil || !ok {
		return ""
	}
	return string(raw)
}

// setSystemReadVersion records the newest bundled release version the user has
// seen, so the system row stops showing as unread.
func (a *app) setSystemReadVersion(ctx context.Context, version string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	return a.store.PutBlob(ctx, systemReadKey, []byte(version))
}

// setReadMarker advances one channel's read marker and persists the set. It
// only moves forward, so an out-of-order update cannot un-read messages.
func (a *app) setReadMarker(ctx context.Context, community, channel string, at uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return errors.New("concord gui: not initialized")
	}
	key := readMarkerKey(community, channel)
	if a.readMarkers == nil {
		a.readMarkers = map[string]uint64{}
	}
	if at <= a.readMarkers[key] {
		return nil
	}
	a.readMarkers[key] = at
	encoded, err := json.Marshal(a.readMarkers)
	if err != nil {
		return err
	}
	// The channel's unread flag changed, so drop the cached rail.
	a.invalidateRailSnapshotLocked(ctx)
	return a.store.PutBlob(ctx, readMarkersKey, encoded)
}

// ensureEngineLocked returns the engine, building it once there is an account
// to sign with. With no accounts it returns (nil, nil): there is nothing to
// restore yet. Callers must hold a.mu.
func (a *app) ensureEngineLocked(ctx context.Context) (*client.Client, error) {
	if a.engine != nil {
		return a.engine, nil
	}
	if !a.ready {
		return nil, errors.New("concord gui: not initialized")
	}
	if len(a.secrets) == 0 && len(a.externals) == 0 && len(a.bunkers) == 0 {
		return nil, nil
	}
	return a.buildEngineLocked(ctx)
}

// poolAuthConfigLocked builds the NIP-42 AUTH configuration for the relay pool.
// A local account signs with its secret; an external (NIP-07) account signs
// through the browser extension, so a relay that demands AUTH (for example a
// Concord community relay) is reachable without ever handing the engine a raw
// secret (AUTH_TODO). The signer is a stable wrapper that reads the active
// account at call time, so switching accounts updates AUTH without rebuilding
// the pool. Callers must hold a.mu.
func (a *app) poolAuthConfigLocked() nostr.PoolOptions {
	a.refreshAuthSignerLocked()
	signer := authSignerFunc(func(ctx context.Context, ev *nostr.Event) error {
		a.authMu.RLock()
		s := a.authSigner
		a.authMu.RUnlock()
		if s == nil {
			return errors.New("concord gui: no NIP-42 AUTH signer for the active account")
		}
		return s.SignEvent(ctx, ev)
	})
	return nostr.PoolOptions{
		Context:             context.Background(),
		AuthRequiredHandler: signer.SignEvent,
		Cooldowns:           relayCooldowns{store: a.store},
		CooldownTTL:         relayCooldownTTL,
	}
}

// relayCooldowns adapts the app store to nostr.CooldownStore so a relay that
// failed to connect is skipped on the next start instead of paying the dial
// timeout again.
type relayCooldowns struct{ store store.Store }

func (r relayCooldowns) LoadCooldowns() map[string]int64 {
	if r.store == nil {
		return nil
	}
	raw, ok, err := r.store.Blob(context.Background(), relayCooldownsKey)
	if err != nil || !ok || len(raw) == 0 {
		return nil
	}
	var out map[string]int64
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func (r relayCooldowns) SaveCooldowns(until map[string]int64) {
	if r.store == nil {
		return
	}
	encoded, err := json.Marshal(until)
	if err != nil {
		return
	}
	_ = r.store.PutBlob(context.Background(), relayCooldownsKey, encoded)
}

// refreshAuthSignerLocked selects the active account's NIP-42 AUTH signer: its
// secret for a local account, the browser extension for an external (NIP-07)
// account. A NIP-46 bunker stays on the local-secret fallback until the engine
// can expose its remote keyer. Callers must hold a.mu.
func (a *app) refreshAuthSignerLocked() {
	var signer nostr.Signer
	if a.active != (nostr.PubKey{}) {
		if sk, ok := a.secrets[a.active]; ok {
			signer = localAuthSigner{sk: sk}
		} else if _, ok := a.externals[a.active]; ok {
			signer = nip07Keyer{pub: a.active}
		}
	}
	if signer == nil {
		for _, sk := range a.secrets {
			signer = localAuthSigner{sk: sk}
			break
		}
	}
	a.authMu.Lock()
	a.authSigner = signer
	a.authMu.Unlock()
	// The active account may have changed; refresh the lock-free session view.
	a.publishSessionViewLocked()
}

// localAuthSigner adapts a raw secret key to nostr.Signer for NIP-42 AUTH.
type localAuthSigner struct{ sk nostr.SecretKey }

func (s localAuthSigner) GetPublicKey(context.Context) (nostr.PubKey, error) {
	return s.sk.Public(), nil
}

func (s localAuthSigner) SignEvent(_ context.Context, ev *nostr.Event) error { return ev.Sign(s.sk) }

// authSignerFunc is a stable nostr.Signer whose SignEvent delegates to the
// current active-account signer, so the pool's AUTH handler stays valid across
// account switches.
type authSignerFunc func(context.Context, *nostr.Event) error

func (authSignerFunc) GetPublicKey(context.Context) (nostr.PubKey, error) {
	return nostr.ZeroPK, errors.New("concord gui: AUTH signer has no static key")
}

func (f authSignerFunc) SignEvent(ctx context.Context, ev *nostr.Event) error { return f(ctx, ev) }

// buildEngineLocked builds the relay pool and client from the current
// accounts, restores persisted sessions, and starts their Run loops. Callers
// must hold a.mu.
func (a *app) buildEngineLocked(ctx context.Context) (*client.Client, error) {
	pl := nostr.NewPool(a.poolAuthConfigLocked())
	// The engine shares one relay pool and keeps the Outbox∪Inbox union as its
	// default read/write set for community planes (a true NIP-65 read/write
	// split of those planes remains future engine work). The DM plane is wired
	// separately through Config.DmRelays, so the DM relays are deliberately NOT
	// part of this union: a dead DM relay must not enter the community relay
	// set, where it would stall every community fetch and subscription.
	engineRelays := mergeRelaySets(a.relays, a.settings.InboxRelays)
	// Warm the relays so the first home-screen load does not pay the
	// cold-connection cost.
	pl.Warm(engineRelays)
	c, err := client.New(client.Config{
		Store:           nonClosingStore{Store: a.store},
		Pool:            pl,
		Relays:          engineRelays,
		ReadRelays:      a.settings.InboxRelays,
		DmRelays:        a.settings.DmRelays,
		DiscoveryRelays: discoveryRelays,
		// Media uploads go through the platform fetch primitive (the worker's
		// network path on Web), so the engine stays free of HTTP I/O.
		Blossom:        blossomUploader{},
		BlossomServers: a.settings.BlossomServers,
		// A larger bus buffer absorbs the first-sync burst (control editions,
		// guestbook changes, recent chat) before the Dart stream starts
		// draining, so transient backpressure does not count as a drop and
		// raise the warning badge (GUI-26).
		BusBuffer: 1024,
	})
	if err != nil {
		pl.Close("build failed")
		return nil, err
	}
	for _, sk := range a.secrets {
		if _, err := c.AddAccount(sk); err != nil {
			_ = c.Close()
			pl.Close("build failed")
			return nil, err
		}
	}
	for pk := range a.externals {
		if _, ok := a.secrets[pk]; ok {
			continue
		}
		if _, err := c.AddExternalAccount(pk, nip07Keyer{pub: pk}); err != nil {
			_ = c.Close()
			pl.Close("build failed")
			return nil, err
		}
	}
	// Bunker accounts re-register offline: the keyer contacts the signer only
	// when a signature or NIP-44 operation is first needed.
	for pk, b := range a.bunkers {
		if _, ok := a.secrets[pk]; ok {
			continue
		}
		if _, ok := a.externals[pk]; ok {
			continue
		}
		if _, err := c.AddBunkerKeyer(client.BunkerAccount{
			Pubkey:    pk,
			Target:    b.Target,
			Relays:    append([]string(nil), b.Relays...),
			ClientKey: b.ClientKey,
		}); err != nil {
			_ = c.Close()
			pl.Close("build failed")
			return nil, err
		}
	}
	opened, err := c.Restore(ctx)
	if err != nil && !errors.Is(err, client.ErrNoStore) {
		_ = c.Close()
		pl.Close("build failed")
		return nil, err
	}
	a.engine, a.pool = c, pl
	a.runCtx, a.runCancel = context.WithCancel(context.Background())
	a.runs = map[sessionRunKey]*sessionRun{}
	a.calls = map[callKey]*callRun{}
	a.dmRuns = map[nostr.PubKey]*sessionRun{}
	a.metadataQueue = nil
	a.metadataQueued = map[[32]byte]bool{}
	a.metadataSyncing = false
	a.metadataSyncDone = nil
	a.metadataSyncedAt = map[[32]byte]time.Time{}
	// Warm each restored session's relays too, so a community's own relays
	// connect before the user opens it (they may differ from the configured set).
	// Runs are started lazily when a community is opened (GUI-27 (A)), so a
	// rebuild does not kick off every community's backfill at once.
	for _, session := range opened {
		pl.Warm(session.Relays())
	}
	// DM is account-level, so every account gets a subscription. An account
	// with no DM relays fails fast (ErrNoDmRelays) and is retried when the
	// settings change rebuilds the engine.
	for _, pk := range a.accountPubKeysLocked() {
		a.startDmRunLocked(c, pk)
	}
	a.publishSessionViewLocked()
	// Start the unread tail probe only once the engine holds the restored
	// sessions: it walks them on a timer to keep rail/channel unread current for
	// communities that are not live-subscribed.
	a.startUnreadProbeLocked(c)
	return c, nil
}

// startDmRunLocked starts one account's DM subscription loop unless it is
// already running. It is a no-op when no DM relay set is configured, since the
// engine would fail fast with ErrNoDmRelays. Callers must hold a.mu.
//
// The loop goroutine never re-acquires a.mu: it only closes its done channel, so
// it cannot race a state reset. Entries persist until the engine is rebuilt or
// closed (closeEngineLocked cancels and clears them).
func (a *app) startDmRunLocked(engine *client.Client, account nostr.PubKey) {
	if a.runCtx == nil || engine == nil || len(a.settings.DmRelays) == 0 {
		return
	}
	if a.dmRuns == nil {
		a.dmRuns = map[nostr.PubKey]*sessionRun{}
	}
	if _, ok := a.dmRuns[account]; ok {
		return
	}
	ctx, cancel := context.WithCancel(a.runCtx)
	run := &sessionRun{cancel: cancel, done: make(chan struct{})}
	a.dmRuns[account] = run
	bus := engine.Bus()
	go func() {
		defer close(run.done)
		err := engine.RunDm(ctx, account)
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, client.ErrClosed) &&
			!errors.Is(err, client.ErrNoDmRelays) && !errors.Is(err, client.ErrNoAccount) {
			bus.Publish(client.ErrorEvent{Op: "dm", Err: err})
		}
	}()
}

// startRunLocked starts one session's Run loop unless it is already running.
// Callers must hold a.mu.
func (a *app) startRunLocked(session *client.Session) {
	if a.runCtx == nil || a.engine == nil || session == nil {
		return
	}
	key := sessionRunKey{account: session.Account(), community: session.CommunityID()}
	if _, ok := a.runs[key]; ok {
		return
	}
	ctx, cancel := context.WithCancel(a.runCtx)
	run := &sessionRun{cancel: cancel, done: make(chan struct{})}
	a.runs[key] = run
	bus := a.engine.Bus()
	go func(s *client.Session) {
		defer close(run.done)
		err := s.Run(ctx)
		// Drop the entry once the loop ends on its own (relay loss), so a
		// later Run can restart it and Status stops reporting it as running.
		a.mu.Lock()
		if a.runs[key] == run {
			delete(a.runs, key)
		}
		a.mu.Unlock()
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, client.ErrClosed) {
			bus.Publish(client.ErrorEvent{Community: s.CommunityID(), Op: "run", Err: err})
		}
	}(session)
}

// stopSessionRun cancels every Run loop for a community and waits for them to
// unwind. It reports whether any loop was running. It does not hold a.mu while
// waiting so a slow shutdown cannot block other handlers.
func (a *app) stopSessionRun(ctx context.Context, community [32]byte) (bool, error) {
	a.mu.Lock()
	if !a.ready {
		a.mu.Unlock()
		return false, errors.New("concord gui: not initialized")
	}
	runs := make([]*sessionRun, 0, 1)
	for key, run := range a.runs {
		if key.community == community {
			runs = append(runs, run)
			delete(a.runs, key)
		}
	}
	a.mu.Unlock()
	if len(runs) == 0 {
		return false, nil
	}
	for _, run := range runs {
		run.cancel()
	}
	for _, run := range runs {
		select {
		case <-run.done:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	return true, nil
}

// runningCommunitiesLocked snapshots which communities currently have a Run
// loop. Callers must hold a.mu.
func (a *app) runningCommunitiesLocked() map[[32]byte]bool {
	out := make(map[[32]byte]bool, len(a.runs))
	for key := range a.runs {
		out[key.community] = true
	}
	return out
}

// startCall starts a presence heartbeat for a channel unless one is already
// running for it. It takes the lock so callers need not hold it.
func (a *app) startCall(session *client.Session, opts client.CallOptions) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runCtx == nil || a.engine == nil || session == nil {
		return
	}
	key := callKey{account: session.Account(), community: session.CommunityID(), channel: opts.Channel}
	if _, ok := a.calls[key]; ok {
		return
	}
	ctx, cancel := context.WithCancel(a.runCtx)
	run := &callRun{cancel: cancel, done: make(chan struct{})}
	a.calls[key] = run
	bus := a.engine.Bus()
	go func(s *client.Session) {
		defer close(run.done)
		err := s.StartCall(ctx, opts)
		a.mu.Lock()
		if a.calls[key] == run {
			delete(a.calls, key)
		}
		a.mu.Unlock()
		if err != nil && !errors.Is(err, context.Canceled) {
			bus.Publish(client.ErrorEvent{Community: s.CommunityID(), Op: "call", Err: err})
		}
	}(session)
}

// stopCall cancels every presence heartbeat for a channel and waits for them
// to announce left. It reports whether any was running.
func (a *app) stopCall(ctx context.Context, community, channel [32]byte) (bool, error) {
	a.mu.Lock()
	if !a.ready {
		a.mu.Unlock()
		return false, errors.New("concord gui: not initialized")
	}
	runs := make([]*callRun, 0, 1)
	for key, run := range a.calls {
		if key.community == community && key.channel == channel {
			runs = append(runs, run)
			delete(a.calls, key)
		}
	}
	a.mu.Unlock()
	if len(runs) == 0 {
		return false, nil
	}
	for _, run := range runs {
		run.cancel()
	}
	for _, run := range runs {
		select {
		case <-run.done:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	return true, nil
}

func (a *app) closeEngineLocked() {
	if a.runCancel != nil {
		a.runCancel()
		a.runCancel = nil
		a.runCtx = nil
	}
	a.runs = nil
	a.calls = nil
	a.dmRuns = nil
	a.syncingCommunityList = false
	a.communityListSyncDone = nil
	a.unreadProbeDone = nil
	a.communityListSettled = nil
	a.syncingSessions = nil
	a.sessionAutoSyncedAt = nil
	a.warmingUp = false
	a.metadataQueue = nil
	a.metadataQueued = nil
	a.metadataSyncing = false
	a.metadataSyncDone = nil
	a.metadataSyncedAt = nil
	if a.engine != nil {
		_ = a.engine.Close()
		a.engine = nil
	}
	if a.pool != nil {
		a.pool.Close("app shutdown")
		a.pool = nil
	}
	a.publishSessionViewLocked()
}

// engineHasSessionsFor reports whether the engine has already adopted at least
// one community for the account. It is the "cold first sweep" signal for the
// Community List throttle: an account with no sessions still needs retries.
func engineHasSessionsFor(engine *client.Client, account nostr.PubKey) bool {
	for _, session := range engine.Sessions() {
		if session.Account() == account {
			return true
		}
	}
	return false
}

// communityListThrottled reports whether a fresh Community List fetch should
// be skipped. A cold first sweep (no adopted sessions) is never throttled, and
// a rebuilt engine always gets a fresh sync.
func communityListThrottled(last time.Time, lastEngine, engine *client.Client, hasSessions bool) bool {
	return lastEngine == engine &&
		time.Since(last) < communityListSyncInterval &&
		hasSessions
}

// syncCommunityListAsync best-effort refreshes each account's self-encrypted
// Community List in the background, so CommunityService.List can return the
// local view without waiting on relays. Newly adopted sessions publish a Ready
// event on the bus, which the frontend uses to refresh. Only one sync runs at a
// time.
func (a *app) syncCommunityListAsync(engine *client.Client, accounts []nostr.PubKey) {
	a.mu.Lock()
	if !a.ready || engine == nil || a.syncingCommunityList {
		a.mu.Unlock()
		return
	}
	// Once sessions are adopted, repeated List calls (rail reloads from
	// ReadyEvents, re-subscribes after an engine rebuild) must not fan out a
	// fresh multi-relay fetch every second. A cold first sweep has no sessions
	// yet, so it is always allowed to retry.
	if communityListThrottled(a.communityListSyncedAt, a.communityListSyncedEngine,
		engine, engineHasSessionsFor(engine, a.active)) {
		a.mu.Unlock()
		return
	}
	a.communityListSyncedAt = time.Now()
	a.communityListSyncedEngine = engine
	a.syncingCommunityList = true
	done := make(chan struct{})
	a.communityListSyncDone = done
	a.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			a.mu.Lock()
			a.syncingCommunityList = false
			a.communityListSyncDone = nil
			current := a.engine
			currentAccounts := a.accountPubKeysLocked()
			a.mu.Unlock()
			// Adopting a newer NIP-65 relay list (or a settings edit) rebuilds
			// the engine while this sync is in flight. Every openSession then
			// fails with "client: closed", and the memberships would only live
			// in the dead engine's registry — the rail stays empty until the
			// next restart. Retry on the live engine once the flag is free.
			if current != nil && current != engine {
				a.syncCommunityListAsync(current, currentAccounts)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), communityListSyncTimeout)
		defer cancel()
		for _, account := range accounts {
			// Newly adopted memberships are opened, not run: their Run starts
			// when the user opens them (GUI-27 (A)), so a background list sync
			// cannot kick off several backfills at once.
			_, _ = engine.SyncCommunityList(ctx, account)
		}
		// The fetch finished (successfully or not), so an empty rail can now be
		// trusted and the frontend may leave its startup spinner. A failed
		// fetch also settles: the empty state is the honest result, and the
		// connectivity banner reports the network problem.
		a.markCommunityListSettled(engine, accounts)
		a.mu.Lock()
		current := a.engine
		a.mu.Unlock()
		if current != engine {
			// The engine was swapped mid-sync; do not warm a dead client.
			return
		}
		// Now that memberships are open, warm them in the background so a fresh
		// device's first open paints from the store (P2-A). The list was just
		// synced, so the warm-up skips its own list fetch.
		a.warmupAsync(engine, accounts)
	}()
}

// markCommunityListSettled records that a Community List fetch for accounts has
// finished on engine, so List may trust an empty rail for them. Only the live
// engine settles: a fetch that completes after a rebuild describes a closed
// client and must not make the new engine's empty rail look conclusive.
func (a *app) markCommunityListSettled(engine *client.Client, accounts []nostr.PubKey) {
	if engine == nil || len(accounts) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.engine != engine {
		return
	}
	if a.communityListSettled == nil {
		a.communityListSettled = make(map[nostr.PubKey]*client.Client, len(accounts))
	}
	for _, account := range accounts {
		a.communityListSettled[account] = engine
	}
}

// communityListSettledFor reports whether a Community List fetch for account has
// finished on engine. Routes derive ListCommunitiesResponse.Pending from it: an
// empty rail on a fresh store is a "still loading" state, not a confirmed empty
// account.
func (a *app) communityListSettledFor(engine *client.Client, account nostr.PubKey) bool {
	if engine == nil || account == (nostr.PubKey{}) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.communityListSettled[account] == engine
}

// warmupAsync sweeps and folds every membership's state planes and pulls each
// channel's newest page in the background, so the first open of a community
// paints from the local store instead of waiting on relays (P2-A). It is
// best-effort and bounded: a dead relay or an undecryptable channel is
// skipped, and an engine rebuild or Close cancels it through runCtx. Only one
// warm-up runs at a time.
func (a *app) warmupAsync(engine *client.Client, accounts []nostr.PubKey) {
	a.mu.Lock()
	if !a.ready || engine == nil || a.engine != engine || a.warmingUp || a.runCtx == nil {
		a.mu.Unlock()
		return
	}
	a.warmingUp = true
	runCtx := a.runCtx
	a.bgWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.bgWG.Done()
		defer func() {
			a.mu.Lock()
			a.warmingUp = false
			a.mu.Unlock()
		}()
		parent := context.Background()
		if runCtx != nil {
			parent = runCtx
		}
		ctx, cancel := context.WithTimeout(parent, warmupTimeout)
		defer cancel()
		for _, account := range accounts {
			if ctx.Err() != nil {
				return
			}
			_, _ = engine.WarmupCommunities(ctx, account, client.WarmupOptions{SkipList: true, SkipChannels: true})
		}
	}()
}

// Unread tail probe defaults. The probe is the only thing that tells the rail
// about a community that was not opened this session: Runs start lazily on open
// (GUI-27 (A)), so without it unread stays at whatever the previous session
// stored until a channel is opened and its full history catch-up runs.
const (
	// unreadProbeInterval is how often every active-account community's chat
	// tails are refreshed from the relays.
	unreadProbeInterval = 20 * time.Second
	// unreadProbeFirstDelay lets the open community's own sync land before the
	// first probe competes for the Web worker.
	unreadProbeFirstDelay = 5 * time.Second
	// unreadProbeTimeout bounds one community's tail fetch. The probe walks the
	// communities one at a time, so a dead relay set delays the rest of the pass
	// by at most this much per community rather than stacking.
	unreadProbeTimeout = 10 * time.Second
)

// startUnreadProbeLocked starts the background unread tail probe. Callers must
// hold a.mu.
func (a *app) startUnreadProbeLocked(engine *client.Client) {
	if engine == nil || a.runCtx == nil {
		return
	}
	ctx := a.runCtx
	done := make(chan struct{})
	a.unreadProbeDone = done
	go func() {
		defer close(done)
		timer := time.NewTimer(unreadProbeFirstDelay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			a.probeUnreadTails(ctx, engine)
			timer.Reset(unreadProbeInterval)
		}
	}()
}

// probeUnreadTails catches every active-account community's Chat Plane tails up
// with the relays, so the store-derived unread badges (rail and channel list)
// stay current without a live Run.
//
// Unread is derived from the store, and the store only gains chat through a
// community's Run (started when it is opened) or a channel's catch-up (started
// when it is opened). A message that arrives while neither is active is
// therefore invisible — the reported "I waited, the channel showed no unread,
// and opening it revealed new messages" — even though the relays hold it. The
// probe closes that gap with one bounded request per community: the newest
// wraps only, no backfill, no folding, no MessageEvents.
//
// When new wraps landed it announces the community with a ReadyEvent, which
// every consumer already treats as "reload this community's store-derived view"
// (the rail deliberately ignores Sync to avoid its own reload loop, GUI-27).
func (a *app) probeUnreadTails(ctx context.Context, engine *client.Client) {
	a.mu.Lock()
	active := a.active
	current := a.ready && a.engine == engine && active != (nostr.PubKey{})
	a.mu.Unlock()
	if !current {
		return
	}
	for _, session := range engine.Sessions() {
		if session.Account() != active {
			continue
		}
		community := session.CommunityID()
		probeCtx, cancel := context.WithTimeout(ctx, unreadProbeTimeout)
		stored, err := session.SyncChatTails(probeCtx, client.DefaultChatTailLimit)
		cancel()
		if err != nil || stored == 0 {
			continue
		}
		a.mu.Lock()
		current := a.ready && a.engine == engine
		a.mu.Unlock()
		if !current {
			return
		}
		engine.Bus().Publish(client.ReadyEvent{Community: community, Account: active})
	}
}

// syncSessionAsync runs one community's differential sync in the background, so
// a handler can force a fetch without blocking the caller. The engine publishes
// a SyncEvent when it finishes, which the frontend uses to reload. Only one
// sync per community runs at a time.
func (a *app) syncSessionAsync(engine *client.Client, session *client.Session) {
	a.mu.Lock()
	if !a.ready || engine == nil || session == nil || a.engine != engine {
		a.mu.Unlock()
		return
	}
	key := session.CommunityID()
	if a.syncingSessions == nil {
		a.syncingSessions = map[[32]byte]bool{}
	}
	if a.syncingSessions[key] {
		a.mu.Unlock()
		return
	}
	if a.sessionAutoSyncedAt == nil {
		a.sessionAutoSyncedAt = map[[32]byte]time.Time{}
	}
	if last, ok := a.sessionAutoSyncedAt[key]; ok && time.Since(last) < sessionAutoSyncInterval {
		// Another empty List already started the recovery sync recently; a
		// second one would only re-emit Sync and feed the reload loop (GUI-27).
		a.mu.Unlock()
		return
	}
	a.syncingSessions[key] = true
	a.sessionAutoSyncedAt[key] = time.Now()
	runCtx := a.runCtx
	a.bgWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.bgWG.Done()
		defer func() {
			a.mu.Lock()
			delete(a.syncingSessions, key)
			a.mu.Unlock()
		}()
		parent := context.Background()
		if runCtx != nil {
			parent = runCtx
		}
		ctx, cancel := context.WithTimeout(parent, sessionSyncTimeout)
		defer cancel()
		// State planes only: Chat is fetched per channel on demand
		// (MessageServer.History -> Session.SyncChannel), so the background sync
		// stays light and does not starve the worker (GUI-27).
		_, _ = session.SyncState(ctx)
	}()
}

// reconcileRailAsync recomputes the active account's rail snapshot in the
// background after List served a cached one, persists it, and announces a Ready
// event for every community whose rail entry changed so the frontend reloads
// with fresh metadata. The per-account cooldown bounds the reload loop.
func (a *app) reconcileRailAsync(engine *client.Client, active nostr.PubKey, accounts []nostr.PubKey) {
	a.mu.Lock()
	if !a.ready || engine == nil || a.engine != engine || active == (nostr.PubKey{}) {
		a.mu.Unlock()
		return
	}
	if a.railSyncing == nil {
		a.railSyncing = map[nostr.PubKey]bool{}
	}
	if a.railSyncedAt == nil {
		a.railSyncedAt = map[nostr.PubKey]time.Time{}
	}
	if a.railSyncing[active] {
		a.mu.Unlock()
		return
	}
	if last, ok := a.railSyncedAt[active]; ok && time.Since(last) < railReconcileInterval {
		a.mu.Unlock()
		return
	}
	a.railSyncing[active] = true
	a.railSyncedAt[active] = time.Now()
	runCtx := a.runCtx
	a.bgWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.bgWG.Done()
		defer func() {
			a.mu.Lock()
			delete(a.railSyncing, active)
			a.mu.Unlock()
		}()
		parent := context.Background()
		if runCtx != nil {
			parent = runCtx
		}
		ctx, cancel := context.WithTimeout(parent, railReconcileTimeout)
		defer cancel()
		previous, _ := loadRailSnapshot(ctx, active)
		out, pending := buildRail(ctx, engine, active, false)
		out = mergeRailSnapshot(previous, out)
		persistRailSnapshot(ctx, active, out)
		if len(pending) > 0 {
			a.syncMetadataAsync(engine, pending)
		}
		a.syncCommunityListAsync(engine, accounts)
		if sameRail(previous, out) {
			return
		}
		a.mu.Lock()
		current := a.ready && a.engine == engine
		a.mu.Unlock()
		if !current {
			return
		}
		for _, session := range engine.Sessions() {
			if session.Account() != active {
				continue
			}
			engine.Bus().Publish(client.ReadyEvent{
				Community: session.CommunityID(),
				Account:   active,
			})
		}
	}()
}

// syncMetadataAsync queues a lightweight state sync for each session whose
// CORD-02 §6 metadata has not been folded yet, so the rail can render its
// icon/banner without the community being opened (GUI-47). Syncs run one at a
// time through runMetadataSync: a state sync per community at once would compete
// for the single Web worker (GUI-27). The per-community cooldown keeps repeated
// rail reloads from stacking syncs.
func (a *app) syncMetadataAsync(engine *client.Client, sessions []*client.Session) {
	a.mu.Lock()
	if !a.ready || engine == nil || a.engine != engine {
		a.mu.Unlock()
		return
	}
	if a.metadataQueued == nil {
		a.metadataQueued = map[[32]byte]bool{}
	}
	if a.metadataSyncedAt == nil {
		a.metadataSyncedAt = map[[32]byte]time.Time{}
	}
	now := time.Now()
	queued := false
	for _, session := range sessions {
		if session == nil {
			continue
		}
		id := session.CommunityID()
		if a.metadataQueued[id] {
			continue
		}
		if last, ok := a.metadataSyncedAt[id]; ok && now.Sub(last) < metadataSyncInterval {
			continue
		}
		a.metadataQueued[id] = true
		a.metadataQueue = append(a.metadataQueue, id)
		queued = true
	}
	if !queued || a.metadataSyncing {
		a.mu.Unlock()
		return
	}
	a.metadataSyncing = true
	done := make(chan struct{})
	a.metadataSyncDone = done
	parent := a.runCtx
	a.mu.Unlock()

	go a.runMetadataSync(parent, engine, done)
}

// runMetadataSync drains the metadata sync queue sequentially. It stops once
// the engine is replaced or closed, or the queue empties, and reports completion
// through done so Close can wait for it.
func (a *app) runMetadataSync(parent context.Context, engine *client.Client, done chan struct{}) {
	defer close(done)
	if parent == nil {
		parent = context.Background()
	}
	for {
		a.mu.Lock()
		if !a.ready || a.engine != engine || len(a.metadataQueue) == 0 {
			a.metadataSyncing = false
			a.metadataSyncDone = nil
			a.mu.Unlock()
			return
		}
		id := a.metadataQueue[0]
		a.metadataQueue = a.metadataQueue[1:]
		delete(a.metadataQueued, id)
		a.metadataSyncedAt[id] = time.Now()
		a.mu.Unlock()

		session, ok := engine.Session(id)
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(parent, sessionSyncTimeout)
		// Fold stored state, then the network delta for the state planes. A
		// folded metadata edition emits an Edition the rail reloads on.
		_ = session.Load(ctx)
		_, _ = session.SyncState(ctx)
		cancel()
		// A compacted/refounded metadata head is applied through
		// seedPendingEditions, which does not emit an Edition. Announce the
		// community so the rail reloads and picks up the icon pointer (GUI-47);
		// the cooldown prevents this from looping.
		engine.Bus().Publish(client.ReadyEvent{
			Community: id,
			Account:   session.Account(),
		})
	}
}

// waitRelayListSync blocks until the in-flight relay-list reconciliation for
// the active account settles, never past ctx. Reading settings while that sync
// is still in flight would hand the Settings screen the bootstrap defaults, and
// a save there could publish them over the account's real relay list. It
// returns immediately when no sync is running.
func (a *app) waitRelayListSync(ctx context.Context) {
	a.mu.Lock()
	done := a.relayListSyncDone
	a.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// startRelayListSyncLocked starts the background reconciliation of the local
// relay settings with the account's advertised NIP-65 (kind 10002) and NIP-17
// (kind 10050) lists. Only one sync runs at a time. Callers must hold a.mu.
func (a *app) startRelayListSyncLocked(engine *client.Client, account nostr.PubKey) {
	if engine == nil || a.syncingRelayLists {
		return
	}
	a.syncingRelayLists = true
	done := make(chan struct{})
	a.relayListSyncDone = done
	go func() {
		defer close(done)
		defer func() {
			a.mu.Lock()
			a.syncingRelayLists = false
			a.relayListSyncDone = nil
			a.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), relayListSyncTimeout)
		defer cancel()
		lists, err := engine.SyncRelayLists(ctx, account)
		if err != nil {
			return
		}
		a.applyRelayLists(engine, account, lists)
	}()
}

// applyRelayLists adopts a remote relay list when it is newer than the local
// edit time, persists the settings, and rebuilds the engine so the new relay
// sets take effect. A remote list that is older or unchanged is ignored, as is
// one that arrives after the active account changed (a stale sync must not
// rewrite the new account's settings).
func (a *app) applyRelayLists(engine *client.Client, account nostr.PubKey, lists client.RelayLists) {
	a.mu.Lock()
	if !a.ready || a.engine != engine || a.active != account {
		a.mu.Unlock()
		return
	}
	changed := false
	if lists.ReadAt > wire.Millis(a.settings.RelaysUpdatedAt) && (len(lists.Read) > 0 || len(lists.Write) > 0) {
		a.settings.Relays = append([]string(nil), lists.Write...)
		a.settings.InboxRelays = append([]string(nil), lists.Read...)
		a.settings.RelaysUpdatedAt = int64(lists.ReadAt)
		changed = true
	}
	if lists.DmAt > wire.Millis(a.settings.DmRelaysUpdatedAt) && len(lists.Dm) > 0 {
		a.settings.DmRelays = append([]string(nil), lists.Dm...)
		a.settings.DmRelaysUpdatedAt = int64(lists.DmAt)
		changed = true
	}
	if !changed {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), relayListSyncTimeout)
	defer cancel()
	if err := a.persistSettingsLocked(ctx); err != nil {
		a.mu.Unlock()
		return
	}
	a.relays = append([]string(nil), a.settings.Relays...)
	a.closeEngineLocked()
	if _, err := a.buildEngineLocked(ctx); err != nil {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
}

// --- accounts -----------------------------------------------------------

// addAccount registers a secret, persists it, and rebuilds the engine so the
// pool picks up the new signing identity.
func (a *app) addAccount(ctx context.Context, sk nostr.SecretKey) (nostr.PubKey, error) {
	pk := sk.Public()
	if pk == nostr.ZeroPK {
		return nostr.PubKey{}, errors.New("concord gui: invalid secret key")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return nostr.PubKey{}, errors.New("concord gui: not initialized")
	}
	a.secrets[pk] = sk
	// Adding an account makes it active, matching the login flows
	// (loginExternal/loginBunker): "Add another account" should switch to the
	// new identity rather than leave the user on the previous one.
	a.active = pk
	a.refreshAuthSignerLocked()
	if err := a.persistAccountLocked(ctx, pk, sk); err != nil {
		delete(a.secrets, pk)
		return nostr.PubKey{}, err
	}
	if err := a.persistActiveAccountLocked(ctx); err != nil {
		return nostr.PubKey{}, err
	}
	if a.engine == nil {
		if _, err := a.buildEngineLocked(ctx); err != nil {
			return nostr.PubKey{}, err
		}
		a.startRelayListSyncLocked(a.engine, pk)
		return pk, nil
	}
	if _, err := a.engine.AddAccount(sk); err != nil {
		return nostr.PubKey{}, err
	}
	// Restore the account's sessions; their Runs start when opened (GUI-27 (A)).
	if _, err := a.engine.Restore(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return nostr.PubKey{}, err
	}
	a.startDmRunLocked(a.engine, pk)
	// Reconcile the local relay settings with the account's advertised lists.
	a.startRelayListSyncLocked(a.engine, pk)
	return pk, nil
}

// loginExternal registers a web NIP-07 account (no secret) and makes it
// active. The pubkey is persisted so the account reappears on restart; the
// extension is asked to sign only when a session actually publishes.
func (a *app) loginExternal(ctx context.Context, pk nostr.PubKey) (nostr.PubKey, error) {
	if pk == nostr.ZeroPK {
		return nostr.PubKey{}, errors.New("concord gui: invalid pubkey")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return nostr.PubKey{}, errors.New("concord gui: not initialized")
	}
	if a.externals == nil {
		a.externals = map[nostr.PubKey]struct{}{}
	}
	if _, exists := a.externals[pk]; !exists {
		a.externals[pk] = struct{}{}
		if err := a.persistExternalsLocked(ctx); err != nil {
			delete(a.externals, pk)
			return nostr.PubKey{}, err
		}
	}
	a.active = pk
	a.refreshAuthSignerLocked()
	if err := a.persistActiveAccountLocked(ctx); err != nil {
		return nostr.PubKey{}, err
	}
	if a.engine == nil {
		if _, err := a.buildEngineLocked(ctx); err != nil {
			return nostr.PubKey{}, err
		}
		a.startRelayListSyncLocked(a.engine, pk)
		return pk, nil
	}
	if _, ok := a.secrets[pk]; !ok {
		if _, err := a.engine.AddExternalAccount(pk, nip07Keyer{pub: pk}); err != nil {
			return nostr.PubKey{}, err
		}
	}
	// Restore the account's sessions; their Runs start when opened (GUI-27 (A)).
	if _, err := a.engine.Restore(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return nostr.PubKey{}, err
	}
	a.startDmRunLocked(a.engine, pk)
	// Reconcile the local relay settings with the account's advertised lists.
	a.startRelayListSyncLocked(a.engine, pk)
	return pk, nil
}

func (a *app) persistExternalsLocked(ctx context.Context) error {
	pubkeys := make([]string, 0, len(a.externals))
	for pk := range a.externals {
		pubkeys = append(pubkeys, pk.Hex())
	}
	sort.Strings(pubkeys)
	encoded, err := json.Marshal(pubkeys)
	if err != nil {
		return err
	}
	return a.store.PutBlob(ctx, externalAccountsKey, encoded)
}

// bunkerRecord is the persisted form of one bunker account. The device key and
// the connect secret are sealed with the app encryption key, and the URI is
// stored without its secret, so a stolen database cannot authorize a new client.
type bunkerRecord struct {
	Pubkey    string   `json:"pubkey"`
	URI       string   `json:"uri"`
	Target    string   `json:"target"`
	Relays    []string `json:"relays"`
	Secret    string   `json:"secret,omitempty"`
	ClientKey string   `json:"client_key"`
}

// sanitizeBunkerURI rebuilds a bunker:// URI without its secret query parameter,
// so the persisted URI is safe to store in the clear.
func sanitizeBunkerURI(parsed client.BunkerURI) string {
	uri := "bunker://" + parsed.Target.Hex()
	sep := "?"
	for _, relay := range parsed.Relays {
		uri += sep + "relay=" + relay
		sep = "&"
	}
	return uri
}

// loginBunker registers a NIP-46 remote-signer account from a bunker:// URI and
// makes it active. The account secret stays with the signer; only the device's
// throwaway key is persisted (sealed). An existing device key for the same
// signer is reused so the signer keeps recognizing this device.
func (a *app) loginBunker(ctx context.Context, uri string) (nostr.PubKey, error) {
	parsed, err := client.ParseBunkerURI(uri)
	if err != nil {
		return nostr.PubKey{}, err
	}
	a.mu.Lock()
	if !a.ready {
		a.mu.Unlock()
		return nostr.PubKey{}, errors.New("concord gui: not initialized")
	}
	var clientKey nostr.SecretKey
	for _, b := range a.bunkers {
		if b.Target == parsed.Target {
			clientKey = b.ClientKey
			break
		}
	}
	engine, err := a.ensureEngineLocked(ctx)
	if err != nil {
		a.mu.Unlock()
		return nostr.PubKey{}, err
	}
	if engine == nil {
		engine, err = a.buildEngineLocked(ctx)
		if err != nil {
			a.mu.Unlock()
			return nostr.PubKey{}, err
		}
	}
	a.mu.Unlock()

	pub, key, err := engine.AddBunkerAccount(ctx, uri, clientKey)
	if err != nil {
		return nostr.PubKey{}, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bunkers == nil {
		a.bunkers = map[nostr.PubKey]bunkerAccount{}
	}
	a.bunkers[pub] = bunkerAccount{
		URI:       sanitizeBunkerURI(parsed),
		Target:    parsed.Target,
		Relays:    append([]string(nil), parsed.Relays...),
		Secret:    parsed.Secret,
		ClientKey: key,
	}
	a.active = pub
	a.refreshAuthSignerLocked()
	if err := a.persistBunkersLocked(ctx); err != nil {
		delete(a.bunkers, pub)
		return nostr.PubKey{}, err
	}
	if err := a.persistActiveAccountLocked(ctx); err != nil {
		return nostr.PubKey{}, err
	}
	// Restore the account's sessions; their Runs start when opened (GUI-27 (A)).
	if _, err := engine.Restore(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return nostr.PubKey{}, err
	}
	a.startDmRunLocked(engine, pub)
	// Reconcile the local relay settings with the account's advertised lists.
	a.startRelayListSyncLocked(engine, pub)
	return pub, nil
}

// persistBunkersLocked rewrites the sealed bunker account records. Callers must
// hold a.mu.
func (a *app) persistBunkersLocked(ctx context.Context) error {
	records := make([]bunkerRecord, 0, len(a.bunkers))
	for pk, b := range a.bunkers {
		sealed, err := sealSecret(a.aek, []byte(b.ClientKey.Hex()))
		if err != nil {
			return err
		}
		rec := bunkerRecord{
			Pubkey:    pk.Hex(),
			URI:       b.URI,
			Target:    b.Target.Hex(),
			Relays:    append([]string(nil), b.Relays...),
			ClientKey: base64.StdEncoding.EncodeToString(sealed),
		}
		if b.Secret != "" {
			sealedSecret, err := sealSecret(a.aek, []byte(b.Secret))
			if err != nil {
				return err
			}
			rec.Secret = base64.StdEncoding.EncodeToString(sealedSecret)
		}
		records = append(records, rec)
	}
	encoded, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return a.store.PutBlob(ctx, bunkerAccountsKey, encoded)
}

// loadBunkers reads the persisted bunker accounts and unseals their device
// keys. A record whose key cannot be unsealed is skipped; the user can log in
// again.
func loadBunkers(ctx context.Context, st store.Store, key []byte) (map[nostr.PubKey]bunkerAccount, error) {
	out := map[nostr.PubKey]bunkerAccount{}
	raw, ok, err := st.Blob(ctx, bunkerAccountsKey)
	if err != nil || !ok {
		return out, err
	}
	var records []bunkerRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return out, nil
	}
	for _, rec := range records {
		pk, err := nostr.PubKeyFromHex(rec.Pubkey)
		if err != nil {
			continue
		}
		target, err := nostr.PubKeyFromHex(rec.Target)
		if err != nil {
			continue
		}
		sealed, err := base64.StdEncoding.DecodeString(rec.ClientKey)
		if err != nil {
			continue
		}
		plain, err := openSecret(key, sealed)
		if err != nil {
			continue
		}
		clientKey, err := nostr.SecretKeyFromHex(string(plain))
		if err != nil {
			continue
		}
		secret := ""
		if rec.Secret != "" {
			sealedSecret, err := base64.StdEncoding.DecodeString(rec.Secret)
			if err != nil {
				continue
			}
			plainSecret, err := openSecret(key, sealedSecret)
			if err != nil {
				continue
			}
			secret = string(plainSecret)
		}
		out[pk] = bunkerAccount{
			URI:       rec.URI,
			Target:    target,
			Relays:    rec.Relays,
			Secret:    secret,
			ClientKey: clientKey,
		}
	}
	return out, nil
}

func (a *app) listAccounts() ([]string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.accountListLocked(), activeHex(a.active)
}

func (a *app) accountListLocked() []string {
	seen := make(map[nostr.PubKey]struct{}, len(a.secrets)+len(a.externals)+len(a.bunkers))
	out := make([]string, 0, len(a.secrets)+len(a.externals)+len(a.bunkers))
	for pk := range a.secrets {
		seen[pk] = struct{}{}
		out = append(out, pk.Hex())
	}
	for pk := range a.externals {
		if _, ok := seen[pk]; ok {
			continue
		}
		out = append(out, pk.Hex())
	}
	for pk := range a.bunkers {
		if _, ok := seen[pk]; ok {
			continue
		}
		out = append(out, pk.Hex())
	}
	sort.Strings(out)
	return out
}

// accountPubKeysLocked returns every registered account, local and external.
// Callers must hold a.mu.
func (a *app) accountPubKeysLocked() []nostr.PubKey {
	seen := make(map[nostr.PubKey]struct{}, len(a.secrets)+len(a.externals)+len(a.bunkers))
	out := make([]nostr.PubKey, 0, len(a.secrets)+len(a.externals)+len(a.bunkers))
	for pk := range a.secrets {
		seen[pk] = struct{}{}
		out = append(out, pk)
	}
	for pk := range a.externals {
		if _, ok := seen[pk]; ok {
			continue
		}
		out = append(out, pk)
	}
	for pk := range a.bunkers {
		if _, ok := seen[pk]; ok {
			continue
		}
		out = append(out, pk)
	}
	return out
}

// selectAccount makes pubkey the default account for later requests. The
// long-lived engine keeps its original NIP-42 signing identity; only the
// default account for new operations changes. The choice is persisted so a
// reload restores it.
func (a *app) selectAccount(ctx context.Context, pubkey string) error {
	pk, err := nostr.PubKeyFromHex(pubkey)
	if err != nil {
		return fmt.Errorf("concord gui: invalid pubkey: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.hasAccountLocked(pk) {
		return client.ErrNoAccount
	}
	a.active = pk
	a.refreshAuthSignerLocked()
	// Reconcile the newly active account's advertised relay lists; switching
	// accounts must load its relay settings just like a fresh login.
	a.startRelayListSyncLocked(a.engine, pk)
	return a.persistActiveAccountLocked(ctx)
}

// loadActiveAccount reads the pubkey of the account the user last had active,
// or the zero key when unset.
func loadActiveAccount(ctx context.Context, st store.Store) nostr.PubKey {
	if st == nil {
		return nostr.PubKey{}
	}
	raw, ok, err := st.Blob(ctx, activeAccountKey)
	if err != nil || !ok {
		return nostr.PubKey{}
	}
	pk, err := nostr.PubKeyFromHex(strings.TrimSpace(string(raw)))
	if err != nil {
		return nostr.PubKey{}
	}
	return pk
}

// persistActiveAccountLocked stores the active account pubkey so a reload
// restores it. Callers must hold a.mu.
func (a *app) persistActiveAccountLocked(ctx context.Context) error {
	if a.store == nil {
		return nil
	}
	if a.active == (nostr.PubKey{}) {
		return a.store.DeleteBlob(ctx, activeAccountKey)
	}
	return a.store.PutBlob(ctx, activeAccountKey, []byte(a.active.Hex()))
}

// exportSecret returns the local secret for pk, or an error for an external
// (NIP-07) account that has no secret. It is the single path that hands a
// secret to the frontend, gated by an explicit, user-confirmed backup.
func (a *app) exportSecret(pubkey string) (nostr.SecretKey, error) {
	pk, err := nostr.PubKeyFromHex(strings.TrimSpace(pubkey))
	if err != nil {
		return nostr.SecretKey{}, fmt.Errorf("concord gui: invalid pubkey: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sk, ok := a.secrets[pk]
	if !ok {
		if _, external := a.externals[pk]; external {
			return nostr.SecretKey{}, client.ErrExternalSigner
		}
		if _, bunker := a.bunkers[pk]; bunker {
			return nostr.SecretKey{}, client.ErrExternalSigner
		}
		return nostr.SecretKey{}, client.ErrNoAccount
	}
	return sk, nil
}

// deleteAccount removes pk from the keyring, best-effort retires its community
// memberships with Community List tombstones so other devices of the key stop
// re-adopting them, and rebuilds the engine so the account's sessions and Run
// loops disappear. Offline deletion still proceeds locally. It returns the
// remaining accounts and the new active account.
func (a *app) deleteAccount(ctx context.Context, pubkey string) ([]string, string, error) {
	pk, err := nostr.PubKeyFromHex(strings.TrimSpace(pubkey))
	if err != nil {
		return nil, "", fmt.Errorf("concord gui: invalid pubkey: %w", err)
	}

	a.mu.Lock()
	if !a.ready {
		a.mu.Unlock()
		return nil, "", errors.New("concord gui: not initialized")
	}
	if !a.hasAccountLocked(pk) {
		a.mu.Unlock()
		return nil, "", client.ErrNoAccount
	}
	engine := a.engine
	a.mu.Unlock()

	// Retire the memberships on relays first, outside the lock. A failure
	// (offline, no pool) must not block the local deletion.
	if engine != nil {
		leaveCtx, cancel := context.WithTimeout(ctx, accountLeaveTimeout)
		_ = engine.ForgetAccount(leaveCtx, pk, engine.Now())
		cancel()
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.secrets, pk)
	delete(a.externals, pk)
	delete(a.bunkers, pk)
	if a.active == pk {
		a.active = nostr.PubKey{}
		if remaining := a.accountPubKeysLocked(); len(remaining) > 0 {
			a.active = remaining[0]
		}
	}
	if err := a.store.DeleteBlob(ctx, secretKeyPrefix+pk.Hex()); err != nil {
		return nil, "", err
	}
	if err := a.persistAccountIndexLocked(ctx); err != nil {
		return nil, "", err
	}
	if err := a.persistExternalsLocked(ctx); err != nil {
		return nil, "", err
	}
	if err := a.persistBunkersLocked(ctx); err != nil {
		return nil, "", err
	}
	if err := a.persistActiveAccountLocked(ctx); err != nil {
		return nil, "", err
	}
	// Rebuild so the deleted account's sessions and Run loops are dropped.
	// With no accounts left, leave the engine nil like ensureEngineLocked.
	if a.engine != nil {
		a.closeEngineLocked()
		if len(a.secrets) > 0 || len(a.externals) > 0 || len(a.bunkers) > 0 {
			if _, err := a.buildEngineLocked(ctx); err != nil {
				return nil, "", err
			}
		}
	}
	return a.accountListLocked(), activeHex(a.active), nil
}

// logoutAccount signs pk out of this device without retiring its community
// memberships or deleting its local community data: the sessions (access and
// channel keys, refs) stay in the store, so importing the same key again
// restores them via Restore. Unlike deleteAccount it publishes no Community
// List tombstones. It returns the remaining accounts and the new active
// account.
func (a *app) logoutAccount(ctx context.Context, pubkey string) ([]string, string, error) {
	pk, err := nostr.PubKeyFromHex(strings.TrimSpace(pubkey))
	if err != nil {
		return nil, "", fmt.Errorf("concord gui: invalid pubkey: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return nil, "", errors.New("concord gui: not initialized")
	}
	if !a.hasAccountLocked(pk) {
		return nil, "", client.ErrNoAccount
	}
	delete(a.secrets, pk)
	delete(a.externals, pk)
	delete(a.bunkers, pk)
	if a.active == pk {
		a.active = nostr.PubKey{}
		if remaining := a.accountPubKeysLocked(); len(remaining) > 0 {
			a.active = remaining[0]
		}
	}
	// Only the account credential is forgotten; the community access and
	// channel keys are kept for a later login.
	if err := a.store.DeleteBlob(ctx, secretKeyPrefix+pk.Hex()); err != nil {
		return nil, "", err
	}
	if err := a.persistAccountIndexLocked(ctx); err != nil {
		return nil, "", err
	}
	if err := a.persistExternalsLocked(ctx); err != nil {
		return nil, "", err
	}
	if err := a.persistBunkersLocked(ctx); err != nil {
		return nil, "", err
	}
	if err := a.persistActiveAccountLocked(ctx); err != nil {
		return nil, "", err
	}
	// Rebuild so the logged-out account's sessions and Run loops are dropped.
	// With no accounts left, leave the engine nil like ensureEngineLocked.
	if a.engine != nil {
		a.closeEngineLocked()
		if len(a.secrets) > 0 || len(a.externals) > 0 || len(a.bunkers) > 0 {
			if _, err := a.buildEngineLocked(ctx); err != nil {
				return nil, "", err
			}
		}
	}
	return a.accountListLocked(), activeHex(a.active), nil
}

// hasAccountLocked reports whether pk is a local, external, or bunker account.
func (a *app) hasAccountLocked(pk nostr.PubKey) bool {
	if _, ok := a.secrets[pk]; ok {
		return true
	}
	if _, ok := a.externals[pk]; ok {
		return true
	}
	_, ok := a.bunkers[pk]
	return ok
}

// resolveAccountLocked picks the account for a request: the explicit hex
// account, or the active one when empty. Callers must hold a.mu.
func (a *app) resolveAccountLocked(accountHex string) (nostr.PubKey, error) {
	if accountHex == "" {
		if a.active == (nostr.PubKey{}) {
			return nostr.PubKey{}, client.ErrNoAccount
		}
		return a.active, nil
	}
	pk, err := nostr.PubKeyFromHex(accountHex)
	if err != nil {
		return nostr.PubKey{}, fmt.Errorf("concord gui: invalid account: %w", err)
	}
	if !a.hasAccountLocked(pk) {
		return nostr.PubKey{}, client.ErrNoAccount
	}
	return pk, nil
}

// session resolves the engine and the session for one community, releasing
// the app lock before the caller runs its (possibly networked) operation.
//
// The hot path reads a lock-free snapshot of the engine and active account and
// validates the session through SessionFor, so a burst of read handlers does not
// serialize on a.mu (RPC_TODO R7). Any miss (no snapshot, wrong account, a
// closed session, or an invalid community hex) falls back to the locked path.
func (a *app) session(ctx context.Context, communityHex string) (*client.Client, *client.Session, error) {
	id, idErr := parseHex32(communityHex)
	if idErr == nil {
		if v := a.sessionView.Load(); v != nil && v.engine != nil && v.active != (nostr.PubKey{}) {
			if session, ok := v.engine.SessionFor(v.active, id); ok {
				return v.engine, session, nil
			}
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	engine, err := a.ensureEngineLocked(ctx)
	if err != nil {
		return nil, nil, err
	}
	if engine == nil {
		return nil, nil, client.ErrUnknownSession
	}
	if idErr != nil {
		return nil, nil, fmt.Errorf("concord gui: invalid community: %w", idErr)
	}
	session, err := a.sessionForLocked(engine, communityHex)
	if err != nil {
		return nil, nil, err
	}
	a.publishSessionViewLocked()
	return engine, session, nil
}

// publishSessionViewLocked republishes the lock-free session snapshot. Callers
// must hold a.mu; the store is atomic, so readers need no lock.
func (a *app) publishSessionViewLocked() {
	a.sessionView.Store(&sessionViewState{engine: a.engine, active: a.active})
}

// engineSnapshot returns the engine, the resolved account, and a copy of the
// relay set under the lock, so callers can run slow, networked operations
// (create, join) without freezing every other handler.
func (a *app) engineSnapshot(ctx context.Context, accountHex string) (*client.Client, nostr.PubKey, []string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	engine, err := a.ensureEngineLocked(ctx)
	if err != nil {
		return nil, nostr.PubKey{}, nil, err
	}
	if engine == nil {
		return nil, nostr.PubKey{}, nil, client.ErrUnknownSession
	}
	account, err := a.resolveAccountLocked(accountHex)
	if err != nil {
		return nil, nostr.PubKey{}, nil, err
	}
	return engine, account, append([]string(nil), a.relays...), nil
}

// startSessionRun starts one session's Run loop, taking the lock for callers
// that do not already hold it.
func (a *app) startSessionRun(session *client.Session) {
	a.mu.Lock()
	a.startRunLocked(session)
	a.mu.Unlock()
}

// sessionForLocked returns the active account's open session for a community
// hex. The engine can hold sessions for several accounts (a NIP-07 switch adds
// one without rebuilding it), so the lookup is scoped to the active account and
// never falls back to another account's session. Callers must hold a.mu.
func (a *app) sessionForLocked(engine *client.Client, communityHex string) (*client.Session, error) {
	id, err := parseHex32(communityHex)
	if err != nil {
		return nil, fmt.Errorf("concord gui: invalid community: %w", err)
	}
	if a.active == (nostr.PubKey{}) {
		return nil, client.ErrNoAccount
	}
	if session, ok := engine.SessionFor(a.active, id); ok {
		return session, nil
	}
	return nil, client.ErrUnknownSession
}

func activeHex(pk nostr.PubKey) string {
	if pk == (nostr.PubKey{}) {
		return ""
	}
	return pk.Hex()
}

// parseHex32 decodes exactly 32 bytes of hex.
func parseHex32(s string) ([32]byte, error) {
	var out [32]byte
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return out, err
	}
	if len(b) != len(out) {
		return out, fmt.Errorf("expected 32 bytes, got %d", len(b))
	}
	copy(out[:], b)
	return out, nil
}

// --- secret persistence -------------------------------------------------

func (a *app) persistAccountLocked(ctx context.Context, pk nostr.PubKey, sk nostr.SecretKey) error {
	sealed, err := sealSecret(a.aek, []byte(sk.Hex()))
	if err != nil {
		return err
	}
	if err := a.store.PutBlob(ctx, secretKeyPrefix+pk.Hex(), sealed); err != nil {
		return err
	}
	return a.persistAccountIndexLocked(ctx)
}

// persistAccountIndexLocked rewrites the ordered account index after a keyring
// change. Callers must hold a.mu.
func (a *app) persistAccountIndexLocked(ctx context.Context) error {
	encoded, err := json.Marshal(a.accountListLocked())
	if err != nil {
		return err
	}
	return a.store.PutBlob(ctx, accountIndexKey, encoded)
}

func loadAccounts(ctx context.Context, st store.Store, key []byte) (map[nostr.PubKey]nostr.SecretKey, []nostr.PubKey, error) {
	secrets := map[nostr.PubKey]nostr.SecretKey{}
	raw, ok, err := st.Blob(ctx, accountIndexKey)
	if err != nil {
		return secrets, nil, err
	}
	if !ok {
		return secrets, nil, nil
	}
	var hexes []string
	if err := json.Unmarshal(raw, &hexes); err != nil {
		return secrets, nil, fmt.Errorf("corrupt account index: %w", err)
	}
	ordered := make([]nostr.PubKey, 0, len(hexes))
	for _, h := range hexes {
		pk, err := nostr.PubKeyFromHex(h)
		if err != nil {
			continue
		}
		blob, ok, err := st.Blob(ctx, secretKeyPrefix+h)
		if err != nil || !ok {
			continue
		}
		plain, err := openSecret(key, blob)
		if err != nil {
			continue
		}
		sk, err := nostr.SecretKeyFromHex(string(plain))
		if err != nil {
			continue
		}
		secrets[pk] = sk
		ordered = append(ordered, pk)
	}
	return secrets, ordered, nil
}

// deriveKey turns the godash app encryption key into a stable 32-byte AEAD
// key. The key is base64 of 32 random bytes in the template, but hashing the
// decoded (or raw) material keeps any form acceptable.
func deriveKey(appEncryptionKey string) ([]byte, error) {
	if appEncryptionKey == "" {
		return nil, errors.New("empty app encryption key")
	}
	raw, err := base64.StdEncoding.DecodeString(appEncryptionKey)
	if err != nil {
		raw = []byte(appEncryptionKey)
	}
	sum := sha256.Sum256(raw)
	return sum[:], nil
}

func sealSecret(key, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}

func openSecret(key, blob []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(blob) < ns {
		return nil, errors.New("sealed secret too short")
	}
	return gcm.Open(nil, blob[:ns], blob[ns:], nil)
}

// normalizeRelays trims blanks and duplicates while preserving order.
func normalizeRelays(relays []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(relays))
	for _, r := range relays {
		r = strings.TrimSpace(r)
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return out
}

// mergeRelaySets concatenates relay sets into one normalized, duplicate-free
// list, preserving first-seen order. It wires the engine's single pool with
// both the Outbox and Inbox sets.
func mergeRelaySets(sets ...[]string) []string {
	return normalizeRelays(slices.Concat(sets...))
}

// sessionLoadTimeout bounds the local fold performed when a handler needs a
// session's stored state.
const sessionLoadTimeout = 30 * time.Second
