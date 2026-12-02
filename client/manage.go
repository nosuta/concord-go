package client

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// ErrNotStaff reports a write only staff (or the owner) may perform.
var ErrNotStaff = errors.New("client: account holds no control authority")

// ErrNoEditionHead reports an update to an entity that has no folded edition.
var ErrNoEditionHead = errors.New("client: no accepted edition to extend")

// ErrNoChannelKey reports a private channel edit whose key this session does
// not hold: a sealed edition cannot be built without it (CORD-03 §2).
var ErrNoChannelKey = errors.New("client: private channel key is not held")

// controlVac returns the authority citation a non-owner edition must carry,
// or nil for the owner (who needs none). Callers hold s.mu.
func (s *Session) controlVac() *community.Vac {
	if s.account == s.access.Identity.Owner {
		return nil
	}
	return s.actorGrantVac()
}

// actorGrantVac finds the account's current Grant head from the folded audit
// log. Callers hold s.mu.
func (s *Session) actorGrantVac() *community.Vac {
	var best community.AuditEntry
	found := false
	for _, e := range s.state.AuditLog() {
		if e.VSK != community.VSKGrant || e.Actor != s.account {
			continue
		}
		if !found || e.Version > best.Version {
			best, found = e, true
		}
	}
	if !found {
		return nil
	}
	return &community.Vac{GrantEID: best.Entity, Version: best.Version, Hash: best.Hash}
}

// buildControl assembles a control edition with the caller's authority
// citation, refusing non-owner writes that hold no Grant.
func (s *Session) buildControl(build func(vac *community.Vac) (nostr.Event, error)) (nostr.Event, error) {
	s.mu.Lock()
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return nostr.Event{}, ErrNotStaff
	}
	return build(vac)
}

func timestamp(at wire.Millis) (nostr.Timestamp, error) {
	if at < 0 {
		return 0, errors.New("client: negative timestamp")
	}
	return nostr.Timestamp(at / 1000), nil
}

// CreateChannel mints a channel id (and, for a private channel, its
// independent key), publishes the genesis vsk 2 edition, and registers the
// key material on the session (CORD-03 §2).
func (s *Session) CreateChannel(ctx context.Context, def community.ChannelDefinition, at wire.Millis) (community.Channel, error) {
	return s.createChannel(ctx, def, at, false)
}

// createChannel is CreateChannel with a selectable publish mode: bestEffort
// succeeds as soon as one relay accepts, which genesis uses so a single bad
// relay cannot block a fresh community.
func (s *Session) createChannel(ctx context.Context, def community.ChannelDefinition, at wire.Millis, bestEffort bool) (community.Channel, error) {
	ts, err := timestamp(at)
	if err != nil {
		return community.Channel{}, err
	}
	id, err := community.NewChannelID()
	if err != nil {
		return community.Channel{}, err
	}
	def.Deleted = false
	s.mu.Lock()
	v2Active := s.state.Roster.RolesV2Active()
	eb := community.EditionBinding(s.communityID)
	vac := s.controlVac()
	root := s.access.CommunityRoot
	owner := s.access.Identity.Owner
	s.mu.Unlock()
	if s.account != owner && vac == nil {
		return community.Channel{}, ErrNotStaff
	}

	// A Private Channel on a Roles v2 Roster is born at channel_epoch 1: its
	// key is delivered before the first edition, and the edition itself is
	// sealed, naming the creator (CORD-03 §2). A legacy Roster keeps the
	// plain form.
	if def.Private && v2Active {
		key, err := community.NewChannelKey()
		if err != nil {
			return community.Channel{}, err
		}
		keyer, err := s.authorKeyer()
		if err != nil {
			return community.Channel{}, err
		}
		recipients := []nostr.PubKey{s.account}
		if owner != s.account {
			recipients = append(recipients, owner)
		}
		wraps, err := community.ChannelRotation{
			PriorRoot: root, ChannelID: id,
			PrevEpoch: 0, NewEpoch: 1,
			NewKey: key, Rotator: keyer, Members: recipients,
			Vac: vac, At: ts,
		}.Build(ctx)
		if err != nil {
			return community.Channel{}, err
		}
		for _, wrap := range wraps {
			if err := s.client.publishEvent(ctx, s.relays, wrap); err != nil {
				return community.Channel{}, err
			}
		}
		content, err := sealedChannelContent(def, id, key, 1, nil, ptr32([32]byte(s.account)), 0)
		if err != nil {
			return community.Channel{}, err
		}
		rumor, err := community.EditionRumorMarked(
			s.account, community.VSKChannel, id, 1, nil, content, vac, eb, ts,
		)
		if err != nil {
			return community.Channel{}, err
		}
		ch := community.Channel{ID: id, Private: true, Key: &key, Epoch: 1}
		if _, err := s.publishControl(ctx, rumor, bestEffort); err != nil {
			return ch, err
		}
		s.mu.Lock()
		if err := s.state.OpenSealedChannel(id, key); err != nil {
			s.emitError("channel-seal", err)
		}
		s.mu.Unlock()
		if err := s.AddChannel(ch); err != nil {
			return ch, err
		}
		return ch, nil
	}

	ch := community.Channel{ID: id, Private: def.Private}
	if def.Private {
		key, err := community.NewChannelKey()
		if err != nil {
			return community.Channel{}, err
		}
		ch.Key = &key
	}
	rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
		if v2Active {
			return community.ChannelRumorMarked(s.account, id, 1, nil, def, vac, eb, ts)
		}
		return community.ChannelRumor(s.account, id, 1, nil, def, vac, ts)
	})
	if err != nil {
		return community.Channel{}, err
	}
	if _, err := s.publishControl(ctx, rumor, bestEffort); err != nil {
		return ch, err
	}
	if err := s.AddChannel(ch); err != nil {
		return ch, err
	}
	return ch, nil
}

// UpdateChannel publishes a new channel definition. Flipping a public
// channel to private mints a fresh key at the next epoch; flipping back
// drops the key and reverts to the community-root derivation.
func (s *Session) UpdateChannel(ctx context.Context, chID [32]byte, def community.ChannelDefinition, at wire.Millis) (community.Channel, error) {
	return s.updateChannel(ctx, chID, def, at, true)
}

// updateChannel is UpdateChannel with a selectable field-merge policy. A normal
// edit carries over fields the caller did not name; SetChannelCategory instead
// restates the exact field set so it can also *remove* the category field.
func (s *Session) updateChannel(ctx context.Context, chID [32]byte, def community.ChannelDefinition, at wire.Millis, merge bool) (community.Channel, error) {
	ts, err := timestamp(at)
	if err != nil {
		return community.Channel{}, err
	}
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(chID)
	meta, known := s.state.Channel[chID]
	current := s.channels[chID]
	vac := s.controlVac()
	v2Active := s.state.Roster.RolesV2Active()
	eb := community.EditionBinding(s.communityID)
	s.mu.Unlock()
	if !ok {
		return community.Channel{}, ErrUnknownChannel
	}
	if known && meta.Deleted {
		return community.Channel{}, community.ErrChannelDeleted
	}
	if s.account != s.access.Identity.Owner && vac == nil {
		return community.Channel{}, ErrNotStaff
	}
	def.Deleted = false
	// An update restates the whole definition, but the caller only owns the
	// fields it names: carry over the client-specific keys and the top-level
	// fields this client does not interpret (view, topic, position, ...) so a
	// rename or visibility flip cannot drop another client's metadata
	// (CORD-03 §2, CORD-02 §6). An exact restate skips this, so a caller can
	// deliberately clear a field.
	if merge {
		def.Custom = mergeRawFields(meta.Custom, def.Custom)
		def.Extra = mergeRawFields(meta.Extra, def.Extra)
	}
	// On a Roles v2 Roster a Private Channel's metadata is sealed (CORD-03 §2):
	// a later edit is a sealed edition under the held key. Publishing the plain
	// form here would leak the name and view and drop the seal.
	if def.Private && !current.Private {
		// A public→private flip is a key rotation plus a first private edition
		// on every Roster; only the edition's form differs (sealed on v2).
		return s.convertChannelPrivate(ctx, chID, def, at)
	}
	if v2Active && def.Private {
		return s.updateSealedChannel(ctx, chID, def, at)
	}
	next := current
	next.ID = chID
	next.Private = def.Private
	if !def.Private {
		next.Key = nil
	}
	var rumor nostr.Event
	if v2Active {
		rumor, err = community.ChannelRumorMarked(s.account, chID, head.Version+1, &hash, def, vac, eb, ts)
	} else {
		rumor, err = community.ChannelRumor(s.account, chID, head.Version+1, &hash, def, vac, ts)
	}
	if err != nil {
		return community.Channel{}, err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return next, err
	}
	if err := s.AddChannel(next); err != nil {
		return next, err
	}
	return next, nil
}

// sealedChannelContent renders def as a sealed ChannelMetadata edition
// (CORD-03 §2) under key at epoch. prev binds the seal to the edition it
// extends, and creator/publicUntil keep the conversion markers on later edits.
func sealedChannelContent(def community.ChannelDefinition, channelID, key [32]byte, epoch uint64, prev, creator *[32]byte, publicUntil int64) ([]byte, error) {
	if len(def.Name) == 0 || len(def.Name) > community.MaxMetadataName {
		return nil, community.ErrChannelDefinition
	}
	derived, err := ckdf.NewGroupKey(community.LabelChannel, key[:], channelID[:], &epoch)
	if err != nil {
		return nil, err
	}
	plain := community.SealedPlainFromMetadata(community.ChannelMetadata{
		Name:   def.Name,
		Custom: def.Custom,
		Extra:  def.Extra,
	})
	plain.Creator = creator
	plain.PublicUntil = publicUntil
	plain.Prev = prev
	return community.EncodeSealedChannel(plain, derived.ConvKey, epoch, false)
}

// convertChannelPrivate publishes a public Channel's first private edition and
// delivers its key (CORD-03 §2): the id is unchanged, the epoch climbs, and
// def carries the definition the caller wants carried, so a visibility flip and
// a rename can ride one edition. Roles v2 seals it; a legacy Roster keeps the
// plain form.
func (s *Session) convertChannelPrivate(ctx context.Context, chID [32]byte, def community.ChannelDefinition, at wire.Millis) (community.Channel, error) {
	ts, err := timestamp(at)
	if err != nil {
		return community.Channel{}, err
	}
	keyer, err := s.authorKeyer()
	if err != nil {
		return community.Channel{}, err
	}
	s.mu.Lock()
	current := s.channels[chID]
	meta, known := s.state.Channel[chID]
	if !known {
		s.mu.Unlock()
		return community.Channel{}, ErrUnknownChannel
	}
	if meta.Deleted {
		s.mu.Unlock()
		return community.Channel{}, community.ErrChannelDeleted
	}
	if current.Private {
		// Already private: a conversion is a no-op, not a second rotation.
		s.mu.Unlock()
		return current, nil
	}
	vac := s.controlVac()
	if s.account != s.access.Identity.Owner && vac == nil {
		s.mu.Unlock()
		return community.Channel{}, ErrNotStaff
	}
	if !s.state.CanInChannel(s.account, chID, community.PermManageChannels) {
		s.mu.Unlock()
		return community.Channel{}, ErrNotStaff
	}
	root := s.access.CommunityRoot
	// The epoch never reuses a private era: the folded seal height and the
	// locally held key epoch can disagree after a legacy conversion, so take
	// the higher one.
	nextEpoch := s.state.PrivateEpoch[chID]
	if current.Epoch > nextEpoch {
		nextEpoch = current.Epoch
	}
	nextEpoch++
	v2Active := s.state.Roster.RolesV2Active()
	eb := community.EditionBinding(s.communityID)
	head, prev, hasHead := s.state.Fold.Head(chID)
	recipients := make([]nostr.PubKey, 0)
	seen := map[nostr.PubKey]bool{}
	add := func(pk nostr.PubKey) {
		if !seen[pk] {
			seen[pk], recipients = true, append(recipients, pk)
		}
	}
	add(s.account)
	add(s.access.Identity.Owner)
	for _, member := range s.state.Guest.Memberlist() {
		if s.state.WouldViewPrivate(member, chID) {
			add(member)
		}
	}
	s.mu.Unlock()

	newKey, err := community.NewChannelKey()
	if err != nil {
		return community.Channel{}, err
	}
	newEpoch := nextEpoch // never reuse a private era
	wraps, err := community.ChannelRotation{
		PriorRoot: root, ChannelID: chID,
		PrevEpoch: newEpoch - 1, NewEpoch: newEpoch,
		NewKey: newKey, Rotator: keyer, Members: recipients,
		Vac: vac, At: ts,
	}.Build(ctx)
	if err != nil {
		return community.Channel{}, err
	}
	for _, wrap := range wraps {
		if err := s.client.publishEvent(ctx, s.relays, wrap); err != nil {
			return community.Channel{}, err
		}
	}

	var prevPtr *[32]byte
	if hasHead {
		prevPtr = &prev
	}
	// A legacy Roster keeps private metadata in the plain form: its clients
	// predate the seal (CORD-03 §2). Roles v2 seals every field.
	def.Private = true
	var content []byte
	if v2Active {
		content, err = sealedChannelContent(
			def, chID, newKey, newEpoch, prevPtr,
			ptr32([32]byte(s.account)), int64(at),
		)
	} else {
		content, err = def.Encode()
	}
	if err != nil {
		return community.Channel{}, err
	}
	version := uint64(1)
	if hasHead {
		version = head.Version + 1
	}
	var rumor nostr.Event
	if v2Active {
		rumor, err = community.EditionRumorMarked(
			s.account, community.VSKChannel, chID, version, prevPtr, content, vac, eb, ts,
		)
	} else {
		rumor, err = community.EditionRumor(
			s.account, community.VSKChannel, chID, version, prevPtr, content, vac, ts,
		)
	}
	if err != nil {
		return community.Channel{}, err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return community.Channel{}, err
	}

	s.mu.Lock()
	if err := s.state.OpenSealedChannel(chID, newKey); err != nil {
		s.emitError("channel-seal", err)
	}
	s.mu.Unlock()
	updated := current
	updated.Private, updated.Key, updated.Epoch = true, &newKey, newEpoch
	if err := s.AddChannel(updated); err != nil {
		return updated, err
	}
	return updated, nil
}

// updateSealedChannel republishes a private Channel's metadata under its held
// key (CORD-03 §2). The seal carries the whole definition, so a rename or a
// view change neither leaks the name nor drops the fields another client
// wrote.
func (s *Session) updateSealedChannel(ctx context.Context, chID [32]byte, def community.ChannelDefinition, at wire.Millis) (community.Channel, error) {
	ts, err := timestamp(at)
	if err != nil {
		return community.Channel{}, err
	}
	s.mu.Lock()
	current := s.channels[chID]
	meta, known := s.state.Channel[chID]
	head, hash, hasHead := s.state.Fold.Head(chID)
	vac := s.controlVac()
	eb := community.EditionBinding(s.communityID)
	s.mu.Unlock()
	if !known {
		return community.Channel{}, ErrUnknownChannel
	}
	if meta.Deleted {
		return community.Channel{}, community.ErrChannelDeleted
	}
	if !hasHead {
		return community.Channel{}, ErrNoEditionHead
	}
	if !current.Private || current.Key == nil {
		return community.Channel{}, ErrNoChannelKey
	}
	if s.account != s.access.Identity.Owner && vac == nil {
		return community.Channel{}, ErrNotStaff
	}
	content, err := sealedChannelContent(
		def, chID, *current.Key, current.Epoch, &hash,
		meta.Creator, meta.PublicUntil,
	)
	if err != nil {
		return community.Channel{}, err
	}
	rumor, err := community.EditionRumorMarked(
		s.account, community.VSKChannel, chID, head.Version+1, &hash, content, vac, eb, ts,
	)
	if err != nil {
		return community.Channel{}, err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return community.Channel{}, err
	}
	s.mu.Lock()
	if err := s.state.OpenSealedChannel(chID, *current.Key); err != nil {
		s.emitError("channel-seal", err)
	}
	s.mu.Unlock()
	updated := current
	updated.ID = chID
	updated.Private = true
	if err := s.AddChannel(updated); err != nil {
		return updated, err
	}
	return updated, nil
}

// DeleteChannel publishes a terminal deletion: the id is never reused
// (CORD-03 §2), and the local key material is dropped.
func (s *Session) DeleteChannel(ctx context.Context, chID [32]byte, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	meta, known := s.state.Channel[chID]
	head, hash, hasHead := s.state.Fold.Head(chID)
	vac := s.controlVac()
	v2Active := s.state.Roster.RolesV2Active()
	eb := community.EditionBinding(s.communityID)
	s.mu.Unlock()
	if !known || !hasHead {
		return ErrUnknownChannel
	}
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	// A deletion carries the definition content verbatim (CORD-03 §2,
	// CORD-02 §6): keep custom keys and unknown top-level fields so a
	// deletion from this client does not strip metadata another client wrote.
	def := community.ChannelDefinition{
		Name:    meta.Name,
		Private: meta.Private,
		Deleted: true,
		Custom:  meta.Custom,
		Extra:   meta.Extra,
	}
	var rumor nostr.Event
	if v2Active {
		rumor, err = community.ChannelRumorMarked(s.account, chID, head.Version+1, &hash, def, vac, eb, ts)
	} else {
		rumor, err = community.ChannelRumor(s.account, chID, head.Version+1, &hash, def, vac, ts)
	}
	if err != nil {
		return err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.channels, chID)
	delete(s.names, chID)
	s.mu.Unlock()
	return s.client.persistSession(context.Background(), s)
}

// CreateRole mints (when needed) a role id and publishes its genesis
// edition: vsk 1 on a legacy Roster, marked vsk 13 with a rank key once the
// Community has switched to Roles v2 (CORD-04 §2).
func (s *Session) CreateRole(ctx context.Context, role community.Role, at wire.Millis) (community.Role, error) {
	ts, err := timestamp(at)
	if err != nil {
		return community.Role{}, err
	}
	if role.RoleID == ([32]byte{}) {
		id, err := community.NewRoleID()
		if err != nil {
			return community.Role{}, err
		}
		role.RoleID = id
	}
	s.mu.Lock()
	active := s.state.Roster.RolesV2Active()
	if active && role.RankKey == "" {
		// A new Role goes below every existing one; "V" is the first key
		// when the Roster is empty (CORD-04 §2).
		lowest := ""
		for _, r := range s.state.Roster.Roles() {
			if r.RankKey != "" && (lowest == "" || r.RankKey < lowest) {
				lowest = r.RankKey
			}
		}
		role.RankKey, err = community.BetweenRank("", lowest)
	}
	cid := s.communityID
	s.mu.Unlock()
	if err != nil {
		return community.Role{}, err
	}
	if active {
		v2 := community.RoleV2{
			RoleID: role.RoleID, Name: role.Name, Rank: role.RankKey,
			Permissions: role.Permissions, Color: role.Color,
			Display: role.Display, Mentionable: role.Mentionable,
		}
		rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
			return community.RoleV2Rumor(s.account, v2, 1, nil, vac, community.EditionBinding(cid), ts)
		})
		if err != nil {
			return community.Role{}, err
		}
		if _, err := s.PublishControl(ctx, rumor); err != nil {
			return role, err
		}
		return role, nil
	}
	rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
		return community.RoleRumor(s.account, role, 1, nil, vac, ts)
	})
	if err != nil {
		return community.Role{}, err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return role, err
	}
	return role, nil
}

// UpdateRole publishes a new version of an existing role, on the wire form
// the Community currently folds (legacy vsk 1 or marked vsk 13).
func (s *Session) UpdateRole(ctx context.Context, role community.Role, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(role.RoleID)
	active := s.state.Roster.RolesV2Active()
	vac := s.controlVac()
	s.mu.Unlock()
	if !ok {
		return ErrNoEditionHead
	}
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	if !active {
		rumor, err := community.RoleRumor(s.account, role, head.Version+1, &hash, vac, ts)
		if err != nil {
			return err
		}
		_, err = s.PublishControl(ctx, rumor)
		return err
	}
	rank := role.RankKey
	if rank == "" {
		// Preserve the rank carried by the head edition on a partial update
		// (a rename through an older GUI must not move the Role).
		prior, err := community.DecodeRoleV2(head.Content)
		if err != nil {
			return err
		}
		rank = prior.Rank
	}
	v2 := community.RoleV2{
		RoleID: role.RoleID, Name: role.Name, Rank: rank,
		Permissions: role.Permissions, Color: role.Color,
		Display: role.Display, Mentionable: role.Mentionable,
	}
	rumor, err := community.RoleV2Rumor(s.account, v2, head.Version+1, &hash, vac, community.EditionBinding(s.communityID), ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// ActivateRolesV2 moves a legacy Community to Roles v2 (CORD-04 §2): the
// owner carries each legacy Role as the next edition of its own chain with
// a rank key ("V", "W", ...), then publishes @everyone with the standing
// Channel list. The switch is owner-signed and one-way; a client that
// doesn't implement it keeps folding the legacy Roster and stops following
// the Community at the next rotation (the flag day in §2).
func (s *Session) ActivateRolesV2(ctx context.Context, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.account != s.access.Identity.Owner {
		s.mu.Unlock()
		return ErrNotStaff
	}
	if s.state.Roster.RolesV2Active() {
		s.mu.Unlock()
		return nil
	}
	cid := s.communityID
	legacy := s.state.Roster.Roles()
	carried := community.MigrationRoles(legacy)
	eid := community.EveryoneLocator(cid)
	everyHead, everyHash, everyExists := s.state.Fold.Head(eid)
	channels := s.state.ActiveChannels()
	var rumors []nostr.Event
	for i, role := range legacy {
		head, hash, ok := s.state.Fold.Head(role.RoleID)
		version, prev := uint64(1), (*[32]byte)(nil)
		if ok {
			version, prev = head.Version+1, &hash
		}
		rumor, err := community.RoleV2Rumor(s.account, carried[i], version, prev, nil, community.EditionBinding(cid), ts)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		rumors = append(rumors, rumor)
	}
	ids := make([][32]byte, 0, len(channels))
	for _, ch := range channels {
		ids = append(ids, ch.ChannelID)
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if everyExists {
		version, prev = everyHead.Version+1, &everyHash
	}
	everyRumor, err := community.EveryoneRumor(s.account, cid, community.MigrationEveryone(ids), version, prev, nil, ts)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	rumors = append(rumors, everyRumor)
	for _, rumor := range rumors {
		// Best-effort like genesis: one unreachable relay must not stall
		// the switch, and the editions still reach every live relay.
		if _, err := s.publishControl(ctx, rumor, true); err != nil {
			return err
		}
	}
	return nil
}

// publishReductionTenure writes a Tenure before a reduction (CORD-04 §9):
// the member's sealed standing and the Control heads they authored, so the
// decisions they made in office keep standing after the strip or ban. The
// owner needs none, and nobody may seal their own Tenure.
func (s *Session) publishReductionTenure(ctx context.Context, member nostr.PubKey, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if !s.state.Roster.RolesV2Active() || member == s.account || s.account == s.access.Identity.Owner {
		s.mu.Unlock()
		return nil
	}
	rank, bits, present := s.state.Roster.V2Standing(member)
	heads := s.state.Roster.V2SealedHeads(member)
	if !present || len(heads) == 0 {
		s.mu.Unlock()
		return nil
	}
	cid := s.communityID
	eid := community.TenureLocator(cid, member, s.account)
	head, hash, ok := s.state.Fold.Head(eid)
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	vac := s.controlVac()
	s.mu.Unlock()
	if vac == nil {
		return ErrNotStaff
	}
	rumor, err := community.TenureRumor(s.account, cid, member, community.SealedStanding{
		Rank: rank, Permissions: bits, Heads: heads,
	}, version, prev, vac, ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// roleRemoved reports whether next drops any Role the member held before.
func roleRemoved(prior, next [][32]byte) bool {
	for _, id := range prior {
		kept := false
		for _, id2 := range next {
			if id == id2 {
				kept = true
				break
			}
		}
		if !kept {
			return true
		}
	}
	return false
}

// Grant assigns roles to a member, or revokes every role when roleIDs is
// empty. controlWrap optionally carries the staff control key (CORD-04 §2).
func (s *Session) Grant(ctx context.Context, member nostr.PubKey, roleIDs [][32]byte, controlWrap []byte, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	eid := community.GrantLocator(s.communityID, member)
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(eid)
	vac := s.controlVac()
	var priorRoles [][32]byte
	if s.state.Roster.RolesV2Active() {
		for _, role := range s.state.Roster.MemberRoles(member) {
			priorRoles = append(priorRoles, role.RoleID)
		}
	}
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	// A Grant that drops a Role is a strip: seal the member's standing in
	// the same action so their earlier decisions keep standing (§9).
	if roleRemoved(priorRoles, roleIDs) {
		if err := s.publishReductionTenure(ctx, member, at); err != nil {
			return err
		}
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	rumor, err := community.GrantRumor(s.account, s.communityID, community.Grant{
		Member:      member,
		RoleIDs:     roleIDs,
		ControlWrap: controlWrap,
	}, version, prev, vac, ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// SetBanlist replaces the whole banlist (CORD-04 §4).
func (s *Session) SetBanlist(ctx context.Context, members []nostr.PubKey, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	content, err := community.Banlist{Members: members}.Encode()
	if err != nil {
		return err
	}
	eid := community.BanlistLocator(s.communityID)
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(eid)
	vac := s.controlVac()
	v2Active := s.state.Roster.RolesV2Active()
	eb := community.EditionBinding(s.communityID)
	newlyBanned := make([]nostr.PubKey, 0, len(members))
	for _, member := range members {
		if !s.state.Bans.Banned(member) {
			newlyBanned = append(newlyBanned, member)
		}
	}
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	for _, member := range newlyBanned {
		if err := s.publishReductionTenure(ctx, member, at); err != nil {
			return err
		}
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	var rumor nostr.Event
	if v2Active {
		rumor, err = community.EditionRumorMarked(s.account, community.VSKBanlist, eid, version, prev, content, vac, eb, ts)
	} else {
		rumor, err = community.EditionRumor(s.account, community.VSKBanlist, eid, version, prev, content, vac, ts)
	}
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// SetMetadata publishes a new Community-metadata edition at the community_id
// coordinate (CORD-02 §6) and, when the CORD-08 timer changed, posts a timer
// notice into every channel whose key the session holds.
func (s *Session) SetMetadata(ctx context.Context, meta community.Metadata, at wire.Millis) error {
	return s.setMetadata(ctx, meta, at, false)
}

// setMetadata is SetMetadata with a selectable publish mode: bestEffort
// succeeds as soon as one relay accepts, which genesis uses so a single bad
// relay cannot block a fresh community.
func (s *Session) setMetadata(ctx context.Context, meta community.Metadata, at wire.Millis, bestEffort bool) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	content, err := meta.Encode()
	if err != nil {
		return err
	}
	eid := s.communityID
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(eid)
	vac := s.controlVac()
	v2Active := s.state.Roster.RolesV2Active()
	eb := community.EditionBinding(s.communityID)
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	var rumor nostr.Event
	if v2Active {
		rumor, err = community.EditionRumorMarked(s.account, community.VSKMetadata, eid, version, prev, content, vac, eb, ts)
	} else {
		rumor, err = community.EditionRumor(s.account, community.VSKMetadata, eid, version, prev, content, vac, ts)
	}
	if err != nil {
		return err
	}
	if _, err := s.publishControl(ctx, rumor, bestEffort); err != nil {
		return err
	}
	return s.publishTimerNotices(ctx, meta.MessageExpiration, at)
}

// publishTimerNotices posts a CORD-08 §4 notice into each held channel after
// a metadata change.
func (s *Session) publishTimerNotices(ctx context.Context, timer uint64, at wire.Millis) error {
	var firstErr error
	for _, ch := range s.Channels() {
		epoch := ch.Epoch
		if !ch.Private {
			epoch = s.access.RootEpoch
		}
		keys, err := community.ChatKeys(s.access, ch)
		if err != nil {
			firstErr = firstOr(firstErr, err)
			continue
		}
		set, err := keys.KeySet()
		if err != nil {
			firstErr = firstOr(firstErr, err)
			continue
		}
		rumor, err := community.TimerNoticeRumor(s.account, ch.ID, epoch, timer, at)
		if err != nil {
			firstErr = firstOr(firstErr, err)
			continue
		}
		if _, err := s.publish(ctx, community.PlaneChat, set, rumor, nil); err != nil {
			firstErr = firstOr(firstErr, err)
			continue
		}
		s.mu.Lock()
		s.applyChatLocked(ch.ID, rumor)
		s.mu.Unlock()
	}
	return firstErr
}

func firstOr(current, next error) error {
	if current != nil {
		return current
	}
	return next
}

// Kick publishes an authorized Guestbook Kick (CORD-04 §6). The owner acts
// without a resolvable citation; every other actor cites their own Grant.
func (s *Session) Kick(ctx context.Context, target nostr.PubKey, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	// The owner acts supreme and omits the authority citation; every other
	// actor cites its own Grant (CORD-04 §5).
	tags := nostr.Tags{{"p", target.Hex()}}
	if vac != nil {
		tags = append(tags, vac.Tag())
	}
	tags = append(tags, wire.MS(at))
	rumor := nostr.Event{
		Kind:      community.KindKick,
		PubKey:    s.account,
		CreatedAt: ts,
		Content:   "",
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	keys, err := community.GuestbookKeys(s.access)
	if err != nil {
		return err
	}
	set, err := keys.KeySet()
	if err != nil {
		return err
	}
	if _, err := s.publish(ctx, community.PlaneGuestbook, set, rumor, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.applyGuestbookLocked(rumor)
	s.mu.Unlock()
	return nil
}

// SetTimeout publishes a Guestbook Timeout (CORD-04 §8): the moderator
// silences target until the given unix second (0 lifts a standing window).
// Unlike a Control edition a Timeout needs no control_root, but the signer
// must hold MODERATE_MEMBERS and strictly outrank the target.
func (s *Session) SetTimeout(ctx context.Context, target nostr.PubKey, until uint64, at wire.Millis) error {
	return s.publishGuestbookModeration(ctx, community.KindTimeout, target, "", until, at)
}

// SetNickname publishes a Guestbook Nickname (CORD-04 §10). An empty name
// clears it. Setting one's own name needs CHANGE_NICKNAME; another member's
// needs MANAGE_NICKNAMES and a Grant citation.
func (s *Session) SetNickname(ctx context.Context, target nostr.PubKey, name string, at wire.Millis) error {
	return s.publishGuestbookModeration(ctx, community.KindNickname, target, name, 0, at)
}

// publishGuestbookModeration is the shared writer for kinds 3314/3315.
func (s *Session) publishGuestbookModeration(ctx context.Context, kind nostr.Kind, target nostr.PubKey, content string, until uint64, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	tags := nostr.Tags{{"p", target.Hex()}}
	if kind == community.KindTimeout {
		tags = append(tags, nostr.Tag{"until", strconv.FormatUint(until, 10)})
	}
	if target != s.account && vac != nil {
		tags = append(tags, vac.Tag())
	}
	tags = append(tags, wire.MS(at))
	rumor := nostr.Event{
		Kind: kind, PubKey: s.account, CreatedAt: ts,
		Content: content, Tags: tags,
	}
	rumor.ID = rumor.GetID()
	keys, err := community.GuestbookKeys(s.access)
	if err != nil {
		return err
	}
	set, err := keys.KeySet()
	if err != nil {
		return err
	}
	if _, err := s.publish(ctx, community.PlaneGuestbook, set, rumor, nil); err != nil {
		return err
	}
	// Like Kick, fold our own Guestbook write at once so the UI sees the
	// Timeout/Nickname without waiting for the relay loopback.
	s.applyGuestbookLocked(rumor)
	return nil
}

// SetChannelOverwrite publishes one CORD-04 §8 overwrite (vsk 14). The
// scope is a Channel or Category id, and the target is a Role id, a member
// key, or empty for @everyone. allow/deny are masked to the overwritable
// bits by the decoder. Zero/zero is how a cleared overwrite reads.
func (s *Session) SetChannelOverwrite(ctx context.Context, scope [32]byte, kind community.ACLTargetKind, target [32]byte, allow, deny uint64, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	content, err := community.EncodeACL(community.ACL{
		Scope: scope, Kind: kind, TargetID: target, Allow: allow, Deny: deny,
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	cid := s.communityID
	eb := community.EditionBinding(cid)
	locatorTarget := target
	if kind == community.ACLEveryone {
		locatorTarget = [32]byte(community.EveryoneLocator(cid))
	}
	eid := community.ACLLocator(cid, scope, kind, locatorTarget)
	head, hash, ok := s.state.Fold.Head(eid)
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	// vsk 13..18 are marked in EVERY Community, Roles v2 or not (CORD-04 §1).
	rumor, err := community.EditionRumorMarked(s.account, community.VSKACL, eid, version, prev, content, vac, eb, ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// SetChannelSync links a Channel to a Category's overwrites (vsk 17), or
// clears the link when category is nil. A synced Channel resolves permissions
// against the Category scope instead of its own ACLs (CORD-04 §8).
func (s *Session) SetChannelSync(ctx context.Context, channelID [32]byte, category *[32]byte, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if _, ok := s.state.Channel[channelID]; !ok {
		s.mu.Unlock()
		return ErrUnknownChannel
	}
	if category != nil {
		if _, ok := s.state.Categories[*category]; !ok {
			s.mu.Unlock()
			return fmt.Errorf("client: unknown category %x", *category)
		}
	}
	cid := s.communityID
	eid := community.SyncLocator(cid, channelID)
	head, hash, ok := s.state.Fold.Head(eid)
	vac := s.controlVac()
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	content, err := community.EncodeSync(community.Sync{
		Channel: channelID,
		SyncTo:  category,
	})
	if err != nil {
		return err
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if ok {
		version, prev = head.Version+1, &hash
	}
	rumor, err := community.EditionRumorMarked(
		s.account, community.VSKSync, eid, version, prev, content, vac,
		community.EditionBinding(cid), ts,
	)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}
