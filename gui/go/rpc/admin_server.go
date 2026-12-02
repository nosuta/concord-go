package rpc

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// AdminServer implements AdminRPCHandler. Every method delegates to a
// client.Session operation; the engine enforces the CORD-04 permissions.
type AdminServer struct{}

// Permissions reports the active account's effective server-wide permissions
// so the GUI can hide actions the engine would reject. It never bypasses the
// engine's own checks on each write.
func (s *AdminServer) Permissions(ctx context.Context, req *pb.PermissionsRequest) (*pb.PermissionsResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	permissions, owner := session.EffectivePermissions(session.Account())
	return &pb.PermissionsResponse{
		Permissions: permissions,
		Owner:       owner,
		RolesV2:     session.RolesV2Active(),
	}, nil
}

// CanAct returns the subset of req.Bits the active account may apply to one
// member: each bit needs to be held and the actor must strictly outrank the
// target (CORD-04 §3). It is a UI affordance; the write paths re-check.
func (s *AdminServer) CanAct(ctx context.Context, req *pb.CanActRequest) (*pb.CanActResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	target, err := nostr.PubKeyFromHex(req.Target)
	if err != nil {
		return nil, err
	}
	actor := session.Account()
	var allowed uint64
	// Iterate every candidate bit; CanAct takes one bit (a union would require
	// the actor to hold all of them).
	for bit := uint64(1); bit != 0; bit <<= 1 {
		if req.Bits&bit != 0 && session.CanAct(actor, target, bit) {
			allowed |= bit
		}
	}
	return &pb.CanActResponse{Allowed: allowed}, nil
}

// Roles lists the folded role definitions.
func (s *AdminServer) Roles(ctx context.Context, req *pb.RolesRequest) (*pb.RolesResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	roles := session.Roles()
	out := make([]*pb.RoleInfo, 0, len(roles))
	for _, role := range roles {
		out = append(out, roleInfo(role))
	}
	return &pb.RolesResponse{Roles: out}, nil
}

// UpsertRole creates or updates one role (CORD-04 §2).
func (s *AdminServer) UpsertRole(ctx context.Context, req *pb.UpsertRoleRequest) (*pb.UpsertRoleResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	role, err := roleFromRequest(req)
	if err != nil {
		return nil, err
	}
	if req.Id == "" {
		created, err := session.CreateRole(ctx, role, engine.Now())
		if err != nil {
			return nil, err
		}
		return &pb.UpsertRoleResponse{Role: roleInfo(created)}, nil
	}
	if err := session.UpdateRole(ctx, role, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.UpsertRoleResponse{Role: roleInfo(role)}, nil
}

// ChannelOverwrites lists one channel's (or synced Category's) vsk 14
// overwrites. It is read-only; writers still re-check authority.
func (s *AdminServer) ChannelOverwrites(ctx context.Context, req *pb.ChannelOverwritesRequest) (*pb.ChannelOverwritesResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	scope := session.ChannelOverwriteScope(channelID)
	acls := session.ChannelOverwrites(scope)
	out := make([]*pb.ChannelOverwriteInfo, 0, len(acls))
	for _, acl := range acls {
		target := ""
		if acl.Kind != community.ACLEveryone {
			target = hex.EncodeToString(acl.TargetID[:])
		}
		out = append(out, &pb.ChannelOverwriteInfo{
			Kind:   string(acl.Kind),
			Target: target,
			Allow:  acl.Allow,
			Deny:   acl.Deny,
		})
	}
	return &pb.ChannelOverwritesResponse{
		Overwrites: out,
		Scope:      hex.EncodeToString(scope[:]),
	}, nil
}

// SetChannelOverwrite publishes one vsk 14 overwrite for a channel (or the
// Category it syncs to). Zero allow/deny clears the explicit target.
func (s *AdminServer) SetChannelOverwrite(ctx context.Context, req *pb.SetChannelOverwriteRequest) (*pb.SetChannelOverwriteResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	kind, target, err := overwriteTarget(req.Kind, req.Target)
	if err != nil {
		return nil, err
	}
	var scope [32]byte
	if req.Scope != "" {
		scope, err = parseHex32(req.Scope)
		if err != nil {
			return nil, err
		}
	} else {
		channelID, err := parseHex32(req.Channel)
		if err != nil {
			return nil, err
		}
		scope = session.ChannelOverwriteScope(channelID)
	}
	if err := session.SetChannelOverwrite(ctx, scope, kind, target, req.Allow, req.Deny, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SetChannelOverwriteResponse{}, nil
}

// AllOverwrites lists every active overwrite, grouped by Channel/Category
// scope, for the role-centric access editor.
func (s *AdminServer) AllOverwrites(ctx context.Context, req *pb.AllOverwritesRequest) (*pb.AllOverwritesResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	byScope := map[string]*pb.ChannelOverwriteScope{}
	var order []string
	for _, acl := range session.AllOverwrites() {
		scope := hex.EncodeToString(acl.Scope[:])
		group, ok := byScope[scope]
		if !ok {
			group = &pb.ChannelOverwriteScope{Scope: scope}
			byScope[scope] = group
			order = append(order, scope)
		}
		target := ""
		if acl.Kind != community.ACLEveryone {
			target = hex.EncodeToString(acl.TargetID[:])
		}
		group.Overwrites = append(group.Overwrites, &pb.ChannelOverwriteInfo{
			Kind:   string(acl.Kind),
			Target: target,
			Allow:  acl.Allow,
			Deny:   acl.Deny,
		})
	}
	out := make([]*pb.ChannelOverwriteScope, 0, len(order))
	for _, scope := range order {
		out = append(out, byScope[scope])
	}
	return &pb.AllOverwritesResponse{Scopes: out}, nil
}

// SetChannelSync links a channel to a Category's overwrites (vsk 17), or
// clears the link when category is empty.
func (s *AdminServer) SetChannelSync(ctx context.Context, req *pb.SetChannelSyncRequest) (*pb.SetChannelSyncResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	var category *[32]byte
	if req.Category != "" {
		id, err := parseHex32(req.Category)
		if err != nil {
			return nil, err
		}
		category = &id
	}
	if err := session.SetChannelSync(ctx, channelID, category, engine.Now()); err != nil {
		return nil, err
	}
	// The channel list snapshot caches ChannelInfo, including sync_category.
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.SetChannelSyncResponse{}, nil
}

// ActivateRolesV2 performs the owner-signed one-way migration to rank-based
// Roles v2 (CORD-04 §2), enabling overwrites and category inheritance.
func (s *AdminServer) ActivateRolesV2(ctx context.Context, req *pb.ActivateRolesV2Request) (*pb.ActivateRolesV2Response, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	if err := session.ActivateRolesV2(ctx, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.ActivateRolesV2Response{}, nil
}

// overwriteTarget validates the wire form of an overwrite target.
func overwriteTarget(kind, target string) (community.ACLTargetKind, [32]byte, error) {
	switch community.ACLTargetKind(kind) {
	case community.ACLEveryone:
		if target != "" {
			return "", [32]byte{}, errors.New("rpc: everyone overwrite carries no target")
		}
		return community.ACLEveryone, [32]byte{}, nil
	case community.ACLRole, community.ACLMember:
		id, err := parseHex32(target)
		if err != nil {
			return "", [32]byte{}, err
		}
		return community.ACLTargetKind(kind), id, nil
	default:
		return "", [32]byte{}, errors.New("rpc: unknown overwrite kind")
	}
}

// Grant assigns roles to a member, or revokes every role when none is given.
func (s *AdminServer) Grant(ctx context.Context, req *pb.GrantRequest) (*pb.GrantResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	member, err := nostr.PubKeyFromHex(req.Member)
	if err != nil {
		return nil, err
	}
	roleIDs := make([][32]byte, 0, len(req.Roles))
	for _, roleHex := range req.Roles {
		id, err := parseHex32(roleHex)
		if err != nil {
			return nil, err
		}
		roleIDs = append(roleIDs, id)
	}
	if err := session.Grant(ctx, member, roleIDs, nil, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.GrantResponse{}, nil
}

// Banlist returns the folded Banlist.
func (s *AdminServer) Banlist(ctx context.Context, req *pb.BanlistRequest) (*pb.BanlistResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	bans := session.Banlist()
	out := make([]string, 0, len(bans))
	for _, pk := range bans {
		out = append(out, pk.Hex())
	}
	return &pb.BanlistResponse{Members: out}, nil
}

// SetBanlist replaces the community's Banlist (CORD-04 §4).
func (s *AdminServer) SetBanlist(ctx context.Context, req *pb.SetBanlistRequest) (*pb.SetBanlistResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	members := make([]nostr.PubKey, 0, len(req.Members))
	for _, memberHex := range req.Members {
		pk, err := nostr.PubKeyFromHex(memberHex)
		if err != nil {
			return nil, err
		}
		members = append(members, pk)
	}
	if err := session.SetBanlist(ctx, members, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SetBanlistResponse{}, nil
}

// Kick removes one member via an authorized Guestbook Kick (CORD-04 §6).
func (s *AdminServer) Kick(ctx context.Context, req *pb.KickRequest) (*pb.KickResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	member, err := nostr.PubKeyFromHex(req.Member)
	if err != nil {
		return nil, err
	}
	if err := session.Kick(ctx, member, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.KickResponse{}, nil
}

// SetTimeout publishes a CORD-04 §8 Guestbook Timeout. The engine checks
// MODERATE_MEMBERS and strict outranking before accepting the write.
func (s *AdminServer) SetTimeout(ctx context.Context, req *pb.SetTimeoutRequest) (*pb.SetTimeoutResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	member, err := nostr.PubKeyFromHex(req.Member)
	if err != nil {
		return nil, err
	}
	if err := session.SetTimeout(ctx, member, req.Until, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SetTimeoutResponse{}, nil
}

// SetNickname publishes a CORD-04 §10 Guestbook Nickname. An empty name clears
// the standing nickname.
func (s *AdminServer) SetNickname(ctx context.Context, req *pb.SetNicknameRequest) (*pb.SetNicknameResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	member, err := nostr.PubKeyFromHex(req.Member)
	if err != nil {
		return nil, err
	}
	if err := session.SetNickname(ctx, member, req.Name, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SetNicknameResponse{}, nil
}

// SetMetadata publishes a Community-metadata edition (CORD-02 §6, CORD-08).
func (s *AdminServer) SetMetadata(ctx context.Context, req *pb.SetMetadataRequest) (*pb.SetMetadataResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	meta, _ := session.Metadata()
	meta.Name = req.Name
	meta.Description = req.Description
	meta.Relays = req.Relays
	meta.MessageExpiration = req.MessageExpiration
	if err := session.SetMetadata(ctx, meta, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SetMetadataResponse{}, nil
}

// Refound rolls the Community to the next epoch, cutting off removed members
// (CORD-06 §3). It syncs first so the recipient set reflects the folded state.
func (s *AdminServer) Refound(ctx context.Context, req *pb.RefoundRequest) (*pb.RefoundResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	removed := make([]nostr.PubKey, 0, len(req.Remove))
	for _, memberHex := range req.Remove {
		pk, err := nostr.PubKeyFromHex(memberHex)
		if err != nil {
			return nil, err
		}
		removed = append(removed, pk)
	}
	if engine.Config().Pool != nil {
		syncCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		// The recipient set comes from the folded Guestbook, so the state-only
		// pass is enough; pulling every channel would cost a large community
		// for nothing.
		if _, err := session.SyncState(syncCtx); err != nil {
			// A failed catch-up is not fatal: refound still uses the local fold.
			_ = err
		}
		cancel()
	}
	refoundCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	access, err := session.Refound(refoundCtx, client.RefoundOptions{Removed: removed, At: engine.Now()})
	if err != nil {
		return nil, err
	}
	return &pb.RefoundResponse{Epoch: access.RootEpoch}, nil
}

// Dissolve seals the community read-only with an owner-signed tombstone
// (CORD-02 §9).
func (s *AdminServer) Dissolve(ctx context.Context, req *pb.DissolveRequest) (*pb.DissolveResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	if _, err := session.Dissolve(ctx, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.DissolveResponse{}, nil
}

func roleInfo(role community.Role) *pb.RoleInfo {
	info := &pb.RoleInfo{
		Id:          hex.EncodeToString(role.RoleID[:]),
		Name:        role.Name,
		Permissions: role.Permissions,
		Position:    role.Position,
		Color:       role.Color,
		ScopeServer: role.ScopeServer,
		Rank:        role.RankKey,
		Display:     role.Display,
		Mentionable: role.Mentionable,
		Deleted:     role.Deleted,
	}
	if !role.ScopeServer {
		info.ScopeChannel = hex.EncodeToString(role.ScopeChan[:])
	}
	return info
}

func roleFromRequest(req *pb.UpsertRoleRequest) (community.Role, error) {
	role := community.Role{
		Name:        req.Name,
		Permissions: req.Permissions,
		Position:    req.Position,
		Color:       req.Color,
		ScopeServer: req.ScopeChannel == "",
		RankKey:     req.Rank,
		Display:     req.Display,
		Mentionable: req.Mentionable,
	}
	if req.Id != "" {
		id, err := parseHex32(req.Id)
		if err != nil {
			return community.Role{}, err
		}
		role.RoleID = id
	}
	if req.ScopeChannel != "" {
		scope, err := parseHex32(req.ScopeChannel)
		if err != nil {
			return community.Role{}, err
		}
		role.ScopeChan = scope
	}
	return role, nil
}
