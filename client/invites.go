package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// ErrInviteNotInList reports a link signer the account never minted or has
// already retired, so there is nothing to refresh.
var ErrInviteNotInList = errors.New("client: invite signer is not in the account's invite list")

// InviteOptions tunes a created invite link.
type InviteOptions struct {
	// Label is echoed on accepting Join rumors for per-link attribution.
	Label string
	// ExpiresAt, when non-zero, is a unix-ms deadline after which joins are
	// refused while the preview still renders.
	ExpiresAt int64
	// Channels lists the private channels whose keys the bundle vends, by id.
	// Empty (the default) shares public channels only: a bearer link should
	// not hand out private channel keys unless the creator chose to. Public
	// channels derive from the community root and need no keys.
	Channels [][32]byte
	// RelayHints are the NIP-19 nprofile relay hints a Direct Invite recipient
	// forwarded. SendDirectInvite queries them for the recipient's advertised
	// kind-10050 DM list and NIP-65 read list without treating them as delivery
	// targets. CreateInvite ignores this field.
	RelayHints []string
}

// Invite is a created invite link. LinkSigner must be retained to revoke the
// link and must never be published; the caller persists it.
type Invite struct {
	Bundle     invite.Bundle
	LinkSigner nostr.SecretKey
	Token      [16]byte
	// Locator is the bundle's naddr coordinate (33301, link_signer, "").
	Locator string
	// Fragment is the link's relay-preserving codec fragment (the token).
	Fragment string
	// Event is the published addressable bundle event (kind 33301).
	Event nostr.Event
}

// URL renders the shareable bare `naddr#fragment` form the resolver accepts.
func (i *Invite) URL() string { return i.Locator + "#" + i.Fragment }

// CreateInvite mints a link token and signer, publishes the encrypted bundle
// event, and extends the creator's Registry so the community reads as Public
// (CORD-05 §1, §5).
func (s *Session) CreateInvite(ctx context.Context, opts InviteOptions, at wire.Millis) (*Invite, error) {
	ts, err := timestamp(at)
	if err != nil {
		return nil, err
	}
	token, err := invite.MintToken()
	if err != nil {
		return nil, err
	}
	// Encode the fragment up front: it is the only step that can refuse the
	// community's relay set, and failing here must not leave a published bundle
	// and an extended Registry behind. A community may list more relays than a
	// fragment can carry; the bundle and the locator keep the full set.
	fragment, err := invite.EncodeFragment(token, invite.BootstrapRelays(s.relays))
	if err != nil {
		return nil, err
	}
	linkSigner := nostr.Generate()
	bundle, err := s.inviteBundle(opts)
	if err != nil {
		return nil, err
	}
	event, err := invite.BundleEvent(bundle, linkSigner, token[:], ts)
	if err != nil {
		return nil, err
	}
	inv := &Invite{
		Bundle:     bundle,
		LinkSigner: linkSigner,
		Token:      token,
		Locator:    invite.Locator(linkSigner.Public(), s.relays),
		Fragment:   fragment,
		Event:      event,
	}
	// Persist the signer before the bundle reaches a relay: it is the only way
	// to refresh or revoke the link later (CORD-05 §4), so it must never exist
	// in memory alone. A failure here publishes nothing.
	entry := invite.InviteEntry{
		Token:       token,
		SignerSK:    linkSigner,
		CommunityID: s.communityID,
		URL:         inv.URL(),
		Label:       opts.Label,
		// Both clocks are the caller's unix milliseconds, like
		// InviteOptions.ExpiresAt and the bundle's expires_at.
		CreatedAt: int64(at),
		ExpiresAt: opts.ExpiresAt,
		Epoch:     bundle.RootEpoch,
	}
	// Record the private channel selection so a Refresh re-seals the same set
	// instead of widening or narrowing the link's access.
	if err := entry.SetChannels(opts.Channels); err != nil {
		return nil, err
	}
	if err := s.rememberInvite(ctx, entry); err != nil {
		return nil, err
	}
	if err := s.client.publishEvent(ctx, s.relays, event); err != nil {
		// The mint never reached a relay, so drop it again rather than leave
		// a dead link in the creator's list.
		if dropErr := s.forgetInvite(ctx, token); dropErr != nil {
			s.emitError("invite-list", dropErr)
		}
		return nil, err
	}
	if err := s.updateRegistry(ctx, linkSigner.Public(), true, ts); err != nil {
		// The bundle is live even though the Registry update failed, so the
		// entry stays: the caller can retry the registry or revoke the link.
		return nil, err
	}
	return inv, nil
}

// SendDirectInvite giftwraps the community's invite bundle straight to
// recipient as a CORD-05 §6 Direct Invite. Unlike CreateInvite it publishes no
// addressable bundle and never flips the community Public; delivery targets the
// recipient's kind-10050 DM relays, then their NIP-65 read relays, then the
// relays of the sender's joined communities. NIP-19 nprofile relay hints are
// used only to discover those lists, never as delivery targets themselves.
func (s *Session) SendDirectInvite(ctx context.Context, recipient nostr.PubKey, opts InviteOptions, at wire.Millis) error {
	if s.client.cfg.Pool == nil {
		return ErrNoPool
	}
	if recipient == nostr.ZeroPK || recipient == s.account {
		return invite.ErrDirectInvite
	}
	// CORD-09 §6: a Community client must not hand keys to an applicant whose
	// npub stands on its folded Banlist (a key handoff cannot be retracted).
	if s.isBanned(recipient) {
		return ErrJoinRequestBanned
	}
	signer, ok := s.client.accountSigner(s.account)
	if !ok {
		return ErrNoAccount
	}
	bundle, err := s.inviteBundle(opts)
	if err != nil {
		return err
	}
	createdAt := nostr.Timestamp(0)
	if at > 0 {
		createdAt = nostr.Timestamp(int64(at) / 1000)
	}
	wrap, err := invite.DirectInviteKeyer(ctx, bundle, signer, recipient, createdAt)
	if err != nil {
		return err
	}
	relays, fallback := s.client.directInviteRelays(ctx, s.account, recipient, opts.RelayHints)
	if len(relays) == 0 {
		return ErrPeerNoDmRelays
	}
	if err := s.client.publishEventBestEffort(ctx, relays, wrap); err != nil {
		if len(fallback) == 0 {
			return err
		}
		if fallbackErr := s.client.publishEventBestEffort(ctx, fallback, wrap); fallbackErr != nil {
			return errors.Join(err, fallbackErr)
		}
	}
	atMillis := at
	if atMillis == 0 {
		atMillis = s.client.Now()
	}
	// A direct invite has no coordinate to revoke, so the local sent record is
	// the only way to see or re-send it. Bookkeeping never fails the send.
	if err := s.client.recordSentDirectInvite(ctx, s.account, SentDirectInvite{
		Community: s.communityID,
		Recipient: recipient,
		Label:     opts.Label,
		Channels:  opts.Channels,
		At:        atMillis,
	}); err != nil {
		s.emitError("sent-invites", err)
	}
	return nil
}

// RevokeOptions tunes a link revocation (CORD-05 §4).
type RevokeOptions struct {
	// RotateChannels rotates the key of every private channel the link vended
	// when it was minted. A tombstone only stops new joins: a bearer link
	// decrypts for whoever holds it, so the keys it handed out stay valid until
	// the channel key itself rotates. Rotation is best effort and needs
	// MANAGE_CHANNELS plus the current key; a channel that cannot be rotated is
	// reported in RevokeResult.Skipped and never blocks the revocation.
	RotateChannels bool
}

// RevokeResult reports what a revocation did beyond tombstoning the link.
type RevokeResult struct {
	// Rotated maps every private channel whose key rotated to its new epoch.
	Rotated map[[32]byte]uint64
	// Skipped maps every private channel the link vended that could not be
	// rotated to the reason. The link is revoked regardless, so a caller should
	// surface these as warnings and may retry RotateChannelKey by hand.
	Skipped map[[32]byte]error
	// Refreshed lists this account's other live links that were re-sealed
	// because they vend a rotated channel; without it they would keep handing
	// out the retired key.
	Refreshed []nostr.PubKey
	// RefreshFailed maps a live link that could not be re-sealed to the reason.
	// Its URL still works for joining, but its private channel keys are stale
	// until a Refresh succeeds.
	RefreshFailed map[nostr.PubKey]error
	// DiscoverUnlisted counts the account's Discover announcements deleted
	// because they carried the revoked link.
	DiscoverUnlisted int
}

// RevokeInvite publishes the tombstone for a link and drops it from the
// creator's Registry (CORD-05 §2, §5). With RotateChannels it then rotates the
// keys of the private channels the link vended, so copied-out keys stop
// opening new messages, and re-seals the account's other live links that vend
// those channels so they keep handing out the current key.
func (s *Session) RevokeInvite(ctx context.Context, linkSigner nostr.SecretKey, opts RevokeOptions, at wire.Millis) (*RevokeResult, error) {
	ts, err := timestamp(at)
	if err != nil {
		return nil, err
	}
	event, err := invite.RevocationEvent(linkSigner, ts)
	if err != nil {
		return nil, err
	}
	// Capture the vended selection before retireInvite drops the entry. A read
	// failure only costs the optional rotation; retireInvite reports it.
	var vended [][32]byte
	if opts.RotateChannels {
		if list, err := s.client.LoadInviteList(ctx, s.account); err == nil {
			if entry, ok := inviteEntryBySigner(list, linkSigner.Public()); ok &&
				entry.CommunityID == s.communityID {
				vended = entry.Channels()
			}
		}
	}
	if err := s.client.publishEvent(ctx, s.relays, event); err != nil {
		return nil, err
	}
	if err := s.updateRegistry(ctx, linkSigner.Public(), false, ts); err != nil {
		return nil, err
	}
	// The tombstone already landed, so bookkeeping is best effort: a store
	// failure must not make the caller retry a revocation that took effect.
	if err := s.retireInvite(ctx, linkSigner.Public()); err != nil {
		s.emitError("invite-list", err)
	}
	result := &RevokeResult{}
	// A public Discover listing for the dead link is stale; remove it rather
	// than leave a directory entry that only resolves to a revocation. The read
	// is a relay round-trip, so a failure is reported and never fatal.
	if s.client.cfg.Pool != nil && len(s.client.cfg.Relays) > 0 {
		removed, err := s.client.RemoveDiscoverListingsForLinks(ctx, s.account,
			[]nostr.PubKey{linkSigner.Public()}, at)
		if err != nil {
			s.emitError("discover-unlist", err)
		} else {
			result.DiscoverUnlisted = removed
		}
	}
	for _, channelID := range vended {
		epoch, err := s.RotateChannelKey(ctx, channelID, at)
		if err != nil {
			if result.Skipped == nil {
				result.Skipped = map[[32]byte]error{}
			}
			result.Skipped[channelID] = err
			continue
		}
		if result.Rotated == nil {
			result.Rotated = map[[32]byte]uint64{}
		}
		result.Rotated[channelID] = epoch
	}
	if len(result.Rotated) > 0 {
		s.refreshLinksAfterRotate(ctx, result.Rotated, at, result)
	}
	return result, nil
}

// refreshLinksAfterRotate re-seals this account's other live links that vend a
// rotated channel. Their bundles would otherwise keep distributing the retired
// key, leaving new joiners unable to read the channel. Failures are reported,
// never fatal: the revocation and the rotation already landed.
func (s *Session) refreshLinksAfterRotate(ctx context.Context, rotated map[[32]byte]uint64, at wire.Millis, result *RevokeResult) {
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		// The list read already failed for the retire step, which reported it.
		return
	}
	now := int64(at)
	if now == 0 {
		now = int64(s.client.Now())
	}
	for _, entry := range list.Live(now) {
		if entry.CommunityID != s.communityID {
			continue
		}
		vends := false
		for _, id := range entry.Channels() {
			if _, ok := rotated[id]; ok {
				vends = true
				break
			}
		}
		if !vends {
			continue
		}
		signer := entry.SignerSK.Public()
		if _, err := s.RefreshInvite(ctx, signer, at); err != nil {
			if result.RefreshFailed == nil {
				result.RefreshFailed = map[nostr.PubKey]error{}
			}
			result.RefreshFailed[signer] = err
			continue
		}
		result.Refreshed = append(result.Refreshed, signer)
	}
}

// ForgetInviteLink removes a link signer from this account's Registry without
// a tombstone. Use it for a link whose signer secret is no longer in the local
// Invite List (a lost list, or a mint from another install): the token is gone,
// so the bundle cannot be refreshed or revoked, but the Community should stop
// reading as Public because of it. The URL may still resolve; a rotation or a
// severing Refounding is what retires its keys.
func (s *Session) ForgetInviteLink(ctx context.Context, linkSigner nostr.PubKey, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	return s.updateRegistry(ctx, linkSigner, false, ts)
}

// PruneExpiredResult reports what PruneExpiredInvites retired.
type PruneExpiredResult struct {
	// Pruned lists the expired link signers that were tombstoned locally and
	// dropped from this account's Invite List.
	Pruned []nostr.PubKey
	// RegistryFailed maps a pruned signer whose Registry entry could not be
	// removed. Its token is gone, so it now appears as an orphan and
	// ForgetInviteLink can retry the cleanup.
	RegistryFailed map[nostr.PubKey]error
	// DiscoverUnlisted counts this account's Discover announcements deleted
	// because they carried a pruned link.
	DiscoverUnlisted int
}

// PruneExpiredInvites retires this community's expired links (CORD-05 §4): it
// tombstones each token, drops it from the Invite List so a later merge cannot
// resurrect it, and removes its signer from this account's Registry so the
// link stops keeping the Community Public. Expiry only refuses new joins; the
// Registry carries signers, not deadlines, so without this the Public state
// would outlive the link. It is manual housekeeping: nothing calls it
// automatically, so a creator can still inspect an expired link first.
func (s *Session) PruneExpiredInvites(ctx context.Context, at wire.Millis) (*PruneExpiredResult, error) {
	now := int64(at)
	if now == 0 {
		now = int64(s.client.Now())
	}
	ts, err := timestamp(wire.Millis(now))
	if err != nil {
		return nil, err
	}
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		return nil, err
	}
	result := &PruneExpiredResult{}
	var expired []invite.InviteEntry
	for _, entry := range list.Entries {
		if entry.CommunityID != s.communityID || entry.ExpiresAt == 0 || now < entry.ExpiresAt {
			continue
		}
		if _, live := list.Find(entry.Token); !live {
			continue // an older tombstone already retired it
		}
		expired = append(expired, entry)
	}
	if len(expired) == 0 {
		return result, nil
	}
	// Retire every token in one list edition: a tombstone beats an entry, so a
	// stale copy merged later cannot bring an expired link back.
	for _, entry := range expired {
		list.Revoke(entry.Token, entry.CommunityID)
	}
	kept := list.Entries[:0]
	for _, entry := range list.Entries {
		isExpired := entry.CommunityID == s.communityID &&
			entry.ExpiresAt != 0 && now >= entry.ExpiresAt
		if isExpired {
			result.Pruned = append(result.Pruned, entry.SignerSK.Public())
			continue
		}
		kept = append(kept, entry)
	}
	list.Entries = kept
	if err := s.client.SaveInviteList(ctx, s.account, list); err != nil {
		return nil, err
	}
	if err := s.removeRegistryLinks(ctx, result.Pruned, ts); err != nil {
		// The local retire already landed, so the links are gone from the
		// creator's list. Their Registry entries now show as orphans and can be
		// forgotten individually once the relay problem clears.
		result.RegistryFailed = make(map[nostr.PubKey]error, len(result.Pruned))
		for _, signer := range result.Pruned {
			result.RegistryFailed[signer] = err
		}
	}
	// A public Discover listing for an expired link only resolves to a dead
	// bundle; remove it rather than leave a directory entry. Best effort: the
	// prune itself already landed.
	if s.client.cfg.Pool != nil && len(s.client.cfg.Relays) > 0 {
		removed, err := s.client.RemoveDiscoverListingsForLinks(ctx, s.account, result.Pruned, wire.Millis(now))
		if err != nil {
			s.emitError("discover-unlist", err)
		} else {
			result.DiscoverUnlisted = removed
		}
	}
	return result, nil
}

// removeRegistryLinks republishes this account's Invite-link Registry without
// the given signers in one edition, so batch pruning costs one relay round
// trip. Signers already absent are ignored.
func (s *Session) removeRegistryLinks(ctx context.Context, signers []nostr.PubKey, ts nostr.Timestamp) error {
	if len(signers) == 0 {
		return nil
	}
	drop := make(map[nostr.PubKey]struct{}, len(signers))
	for _, signer := range signers {
		drop[signer] = struct{}{}
	}
	eid := community.InviteRegistryLocator(s.communityID, s.account)
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(eid)
	current := s.state.Registry[eid]
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	links := make([]nostr.PubKey, 0, len(current.LinkSigners))
	changed := false
	for _, existing := range current.LinkSigners {
		if _, gone := drop[existing]; gone {
			changed = true
			continue
		}
		links = append(links, existing)
	}
	if !changed {
		return nil
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	return s.publishInviteRegistry(ctx, links, version, prev, vac, ts)
}

// RefreshInvite re-seals a minted link's bundle at its existing coordinate
// with the session's current access and epoch (CORD-05 §2). The token and link
// signer are unchanged, so the URL already shared keeps working across a
// CORD-06 rotation; only the encrypted bundle is replaced.
func (s *Session) RefreshInvite(ctx context.Context, signer nostr.PubKey, at wire.Millis) (*Invite, error) {
	ts, err := timestamp(at)
	if err != nil {
		return nil, err
	}
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		return nil, err
	}
	entry, ok := inviteEntryBySigner(list, signer)
	if !ok {
		return nil, ErrInviteNotInList
	}
	// The link's fragment and relay hints were fixed at mint time; a refresh
	// replaces the bundle, it does not re-encode the shareable URL.
	_, fragment, err := invite.ParseLink(entry.URL)
	if err != nil {
		return nil, err
	}
	bundle, err := s.inviteBundle(InviteOptions{
		Label:     entry.Label,
		ExpiresAt: entry.ExpiresAt,
		Channels:  entry.Channels(),
	})
	if err != nil {
		return nil, err
	}
	event, err := invite.BundleEvent(bundle, entry.SignerSK, entry.Token[:], ts)
	if err != nil {
		return nil, err
	}
	if err := s.client.publishEvent(ctx, s.relays, event); err != nil {
		return nil, err
	}
	// The fresh bundle is live; recording the epoch is bookkeeping, so a store
	// failure must not report the refresh as failed.
	entry.Epoch = bundle.RootEpoch
	if err := s.replaceInviteEntry(ctx, entry); err != nil {
		s.emitError("invite-list", err)
	}
	return &Invite{
		Bundle:     bundle,
		LinkSigner: entry.SignerSK,
		Token:      entry.Token,
		Locator:    invite.Locator(signer, s.relays),
		Fragment:   fragment,
		Event:      event,
	}, nil
}

// InviteLinksByCreator returns every live link signer in the community paired
// with the account whose signed Registry lists it (CORD-05 §5). Only the
// creator holds a link's token, so another account's entry can be named but
// neither shared nor refreshed here.
func (s *Session) InviteLinksByCreator() []community.ActiveInviteLink {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		return nil
	}
	return s.state.Fold.ActiveInviteLinksByCreator(s.state.Roster)
}

// inviteBundle snapshots the community material a joiner needs: the access
// proof, the relay set, and the keys of the private channels the creator chose
// to share. Public channels derive from the community root and are not
// carried, so an invite with no selection is public-only.
func (s *Session) inviteBundle(opts InviteOptions) (invite.Bundle, error) {
	bundle := invite.Bundle{
		CommunityID:   s.access.Identity.ID,
		Owner:         s.access.Identity.Owner,
		OwnerSalt:     s.access.Identity.OwnerSalt,
		CommunityRoot: s.access.CommunityRoot,
		RootEpoch:     s.access.RootEpoch,
		Relays:        append([]string(nil), s.relays...),
		Label:         opts.Label,
		ExpiresAt:     opts.ExpiresAt,
	}
	if !s.access.Legacy {
		controlPK := s.access.ControlPK
		bundle.ControlPK = &controlPK
	}
	if meta, ok := s.Metadata(); ok {
		bundle.Name = meta.Name
		bundle.Description = meta.Description
		bundle.Icon = meta.Icon
		bundle.Banner = meta.Banner
	}
	creator := s.account
	bundle.Creator = &creator

	names := map[[32]byte]string{}
	for _, ch := range s.ActiveChannels() {
		names[ch.ChannelID] = ch.Name
	}
	held := map[[32]byte]community.Channel{}
	for _, ch := range s.Channels() {
		if ch.Private && ch.Key != nil {
			held[ch.ID] = ch
		}
	}
	seen := map[[32]byte]struct{}{}
	for _, id := range opts.Channels {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ch, ok := held[id]
		if !ok {
			return invite.Bundle{}, fmt.Errorf("%w: %x is not a held private channel", ErrUnknownChannel, id)
		}
		bundle.Channels = append(bundle.Channels, invite.Channel{
			ID:    ch.ID,
			Key:   *ch.Key,
			Epoch: ch.Epoch,
			Name:  names[ch.ID],
		})
	}
	return bundle, nil
}

// updateRegistry publishes the creator's next vsk 8 edition with a link
// signer added or removed (CORD-05 §5).
func (s *Session) updateRegistry(ctx context.Context, link nostr.PubKey, add bool, ts nostr.Timestamp) error {
	eid := community.InviteRegistryLocator(s.communityID, s.account)
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(eid)
	current := s.state.Registry[eid]
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	links := make([]nostr.PubKey, 0, len(current.LinkSigners)+1)
	for _, existing := range current.LinkSigners {
		if existing == link {
			continue
		}
		links = append(links, existing)
	}
	if add {
		links = append(links, link)
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	return s.publishInviteRegistry(ctx, links, version, prev, vac, ts)
}

// publishInviteRegistry seals and publishes one edition of this account's
// Invite-link Registry (CORD-05 §5).
func (s *Session) publishInviteRegistry(ctx context.Context, links []nostr.PubKey, version uint64, prev *[32]byte, vac *community.Vac, ts nostr.Timestamp) error {
	rumor, err := community.RegistryRumor(s.communityID, s.account, version, prev, links, vac, ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// inviteRegistryHead snapshots this account's folded Registry head before a
// rotation. adoptAccess resets the fold, so a severing rotation must extend
// the chain from the head it captured rather than publish a stale version 1.
func (s *Session) inviteRegistryHead() (uint64, *[32]byte, bool) {
	eid := community.InviteRegistryLocator(s.communityID, s.account)
	s.mu.Lock()
	defer s.mu.Unlock()
	head, hash, ok := s.state.Fold.Head(eid)
	if !ok {
		return 0, nil, false
	}
	return head.Version, &hash, true
}

// rememberInvite persists a minted entry in the account's Invite List.
func (s *Session) rememberInvite(ctx context.Context, entry invite.InviteEntry) error {
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		return err
	}
	list.Add(entry)
	return s.client.SaveInviteList(ctx, s.account, list)
}

// forgetInvite removes a token from the Invite List without tombstoning it.
// It is for mints that never became links; a revoked link is retired instead.
func (s *Session) forgetInvite(ctx context.Context, token [16]byte) error {
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		return err
	}
	kept := list.Entries[:0]
	for _, e := range list.Entries {
		if e.Token != token {
			kept = append(kept, e)
		}
	}
	list.Entries = kept
	return s.client.SaveInviteList(ctx, s.account, list)
}

// inviteEntryBySigner finds a live entry by its link signer pubkey.
func inviteEntryBySigner(list invite.InviteList, signer nostr.PubKey) (invite.InviteEntry, bool) {
	for _, e := range list.Entries {
		if e.SignerSK.Public() == signer {
			return e, true
		}
	}
	return invite.InviteEntry{}, false
}

// replaceInviteEntry rewrites a stored entry in place, matched by token. A
// missing entry (a concurrent revoke) is left alone rather than resurrected.
func (s *Session) replaceInviteEntry(ctx context.Context, entry invite.InviteEntry) error {
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		return err
	}
	for i, cur := range list.Entries {
		if cur.Token == entry.Token {
			list.Entries[i] = entry
			break
		}
	}
	return s.client.SaveInviteList(ctx, s.account, list)
}

// retireInvite records the tombstone for a revoked link and drops its secret:
// revocation is terminal (CORD-05 §4), so nothing here is needed again. A
// link minted by an older client build has no entry, which is not an error.
func (s *Session) retireInvite(ctx context.Context, signer nostr.PubKey) error {
	list, err := s.client.LoadInviteList(ctx, s.account)
	if err != nil {
		return err
	}
	entry, ok := inviteEntryBySigner(list, signer)
	if !ok {
		return nil
	}
	list.Revoke(entry.Token, entry.CommunityID)
	kept := list.Entries[:0]
	for _, e := range list.Entries {
		if e.Token != entry.Token {
			kept = append(kept, e)
		}
	}
	list.Entries = kept
	return s.client.SaveInviteList(ctx, s.account, list)
}
