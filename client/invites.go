package client

import (
	"context"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// InviteOptions tunes a created invite link.
type InviteOptions struct {
	// Label is echoed on accepting Join rumors for per-link attribution.
	Label string
	// ExpiresAt, when non-zero, is a unix-ms deadline after which joins are
	// refused while the preview still renders.
	ExpiresAt int64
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
	bundle := s.inviteBundle(opts)
	event, err := invite.BundleEvent(bundle, linkSigner, token[:], ts)
	if err != nil {
		return nil, err
	}
	if err := s.client.publishEvent(ctx, s.relays, event); err != nil {
		return nil, err
	}
	if err := s.updateRegistry(ctx, linkSigner.Public(), true, ts); err != nil {
		return nil, err
	}
	return &Invite{
		Bundle:     bundle,
		LinkSigner: linkSigner,
		Token:      token,
		Locator:    invite.Locator(linkSigner.Public(), s.relays),
		Fragment:   fragment,
		Event:      event,
	}, nil
}

// SendDirectInvite giftwraps the community's invite bundle straight to
// recipient as a CORD-05 §6 Direct Invite. Unlike CreateInvite it publishes no
// addressable bundle and never flips the community Public; delivery targets the
// recipient's kind-10050 DM relays, then their NIP-65 read relays.
func (s *Session) SendDirectInvite(ctx context.Context, recipient nostr.PubKey, opts InviteOptions, at wire.Millis) error {
	if s.client.cfg.Pool == nil {
		return ErrNoPool
	}
	if recipient == nostr.ZeroPK || recipient == s.account {
		return invite.ErrDirectInvite
	}
	signer, ok := s.client.accountSigner(s.account)
	if !ok {
		return ErrNoAccount
	}
	bundle := s.inviteBundle(opts)
	createdAt := nostr.Timestamp(0)
	if at > 0 {
		createdAt = nostr.Timestamp(int64(at) / 1000)
	}
	wrap, err := invite.DirectInviteKeyer(ctx, bundle, signer, recipient, createdAt)
	if err != nil {
		return err
	}
	relays := s.client.directInviteRelays(ctx, recipient)
	if len(relays) == 0 {
		return ErrPeerNoDmRelays
	}
	return s.client.publishEventBestEffort(ctx, relays, wrap)
}

// RevokeInvite publishes the tombstone for a link and drops it from the
// creator's Registry (CORD-05 §2, §5).
func (s *Session) RevokeInvite(ctx context.Context, linkSigner nostr.SecretKey, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	event, err := invite.RevocationEvent(linkSigner, ts)
	if err != nil {
		return err
	}
	if err := s.client.publishEvent(ctx, s.relays, event); err != nil {
		return err
	}
	return s.updateRegistry(ctx, linkSigner.Public(), false, ts)
}

// inviteBundle snapshots the community material a joiner needs: the access
// proof, the relay set, and every private channel key the session holds.
// Public channels derive from the community root and are not carried.
func (s *Session) inviteBundle(opts InviteOptions) invite.Bundle {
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
	for _, ch := range s.Channels() {
		if !ch.Private || ch.Key == nil {
			continue
		}
		bundle.Channels = append(bundle.Channels, invite.Channel{
			ID:    ch.ID,
			Key:   *ch.Key,
			Epoch: ch.Epoch,
			Name:  names[ch.ID],
		})
	}
	return bundle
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
	rumor, err := community.RegistryRumor(s.communityID, s.account, version, prev, links, vac, ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}
