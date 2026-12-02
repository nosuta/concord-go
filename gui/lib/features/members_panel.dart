import 'dart:async';

import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/members_repository.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/member_badges.dart';
import 'package:concord/features/member_sheet.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/role_colors.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/pb/event.pb.dart';

/// MembersPanel lists the memberlist and offers per-member staff actions. It
/// has no [Scaffold]/[AppBar], so a host (the standalone screen or the app
/// shell's right column) can place it wherever it wants.
class MembersPanel extends StatefulWidget {
  const MembersPanel({super.key, required this.api, required this.community});

  final ConcordApi api;
  final Community community;

  @override
  State<MembersPanel> createState() => MembersPanelState();
}

class MembersPanelState extends State<MembersPanel> {
  // The member panel's read model (pages, roles, bans, profiles) lives in
  // MembersRepository; these getters expose it to the build methods.
  MembersRepository get _repo => ConcordData.of(widget.api).members;
  MembersData? get _data => _repo.state(widget.community.id);
  List<Member> get _members => _data?.members ?? const <Member>[];
  List<Role> get _roles => _data?.roles ?? const <Role>[];
  Map<String, Role> get _roleMap => _data?.roleMap ?? const <String, Role>{};
  Set<String> get _bans => _data?.bans ?? const <String>{};
  Map<String, Profile> get _profiles =>
      _data?.profiles ?? const <String, Profile>{};
  Map<String, int> get _groupCounts =>
      _data?.groupCounts ?? const <String, int>{};
  bool get _loading => _data == null || (_data!.loading && _members.isEmpty);
  bool get _loadingMore => _data?.loadingMore ?? false;
  String? get _error {
    if (_streamError != null) return _streamError;
    final error = _data?.error;
    return error == null ? null : '$error';
  }

  // _streamError is a local event-stream failure; it is merged into _error.
  String? _streamError;

  // _entries is the flattened member list (group headers + member rows),
  // rebuilt only when the member/role data changes so a per-frame rebuild is
  // O(visible), not O(members) (perf).
  List<_MemberListEntry> _entries = const <_MemberListEntry>[];
  bool _entriesDirty = true;
  StreamSubscription<Event>? _events;
  Timer? _reloadTimer;
  // Profiles are resolved only for the rows that scroll into view; visible
  // pubkeys are coalesced here and flushed in one batched lookup (perf).
  final Set<String> _pendingProfiles = <String>{};
  Timer? _profileFlushTimer;
  // _ownerGroupId is the engine's sentinel section id for the community owner.
  static const String _ownerGroupId = 'owner';
  final ScrollController _scroll = ScrollController();
  final FocusNode _searchFocus = FocusNode();
  Timer? _searchTimer;
  // _query is the search box's committed query (view state).
  String _query = '';

  @override
  void initState() {
    super.initState();
    _scroll.addListener(_onScroll);
    _repo.addListener(_onRepoChanged);
    // Deferred to a post-frame callback: the repository notifies synchronously
    // when a request starts, which must not run during this widget's build.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _repo.ensure(widget.community.id).ignore();
    });
    _events = widget.api
        .subscribe(community: widget.community.id)
        .listen(
          _onEvent,
          onError: (Object error) {
            if (!mounted) return;
            setState(
              () => _streamError = AppLocalizations.of(
                context,
              ).eventStreamError('$error'),
            );
          },
        );
  }

  /// _onRepoChanged rebuilds the flattened rows when the repository updates.
  void _onRepoChanged() {
    if (!mounted) return;
    setState(() => _entriesDirty = true);
    // A refresh that finished while the user sat at the bottom must continue
    // paging; no new scroll event will arrive on its own. Check after layout so
    // the new scroll extent is known — checking here would re-page forever.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _maybeLoadMore();
    });
  }

  @override
  void dispose() {
    _repo.removeListener(_onRepoChanged);
    _events?.cancel();
    _reloadTimer?.cancel();
    _profileFlushTimer?.cancel();
    _searchTimer?.cancel();
    _scroll.dispose();
    _searchFocus.dispose();
    super.dispose();
  }

  /// _maybeLoadMore requests the next page while the list is near its end.
  /// It also runs after a data update: a refresh can finish while the user is
  /// already at the bottom, with no further scroll event to start the next page.
  void _maybeLoadMore() {
    if (!mounted || !_scroll.hasClients) return;
    final position = _scroll.position;
    if (position.maxScrollExtent - position.pixels <= 400) _loadMore();
  }

  void _onScroll() => _maybeLoadMore();

  /// _onSearchChanged runs the committed query after a short pause, restarting
  /// paging from the first matching page.
  void _onSearchChanged(String value) {
    _searchTimer?.cancel();
    _searchTimer = Timer(const Duration(milliseconds: 300), () {
      if (!mounted) return;
      final next = value.trim();
      if (next == _query) return;
      _query = next;
      // Keep the search box (and focus) visible: reload silently rather than
      // swapping the whole panel for a spinner.
      if (_scroll.hasClients) _scroll.jumpTo(0);
      _load(silent: true);
    });
  }

  void _onEvent(Event event) {
    switch (event.whichEvent()) {
      case Event_Event.membership:
      case Event_Event.ready:
      case Event_Event.edition:
      case Event_Event.sync:
      case Event_Event.refounded:
        _scheduleReload();
      case Event_Event.profiles:
        // The engine refreshed some authors' kind-0 metadata in the
        // background; re-resolve the ones this community shows.
        _repo.refreshProfiles(widget.community.id, event.profiles.pubkeys);
      default:
        break;
    }
  }

  /// _scheduleReload coalesces the burst of Membership/Edition events a first
  /// sync produces into a single silent reload.
  void _scheduleReload() {
    _reloadTimer?.cancel();
    _reloadTimer = Timer(const Duration(milliseconds: 300), () {
      if (mounted) _load(silent: true);
    });
  }

  /// _load refreshes members, roles, and bans through the repository. The
  /// repository overwrites the data only on success, so a background refresh
  /// never replaces a good view with an error.
  Future<void> _load({bool silent = false}) async {
    try {
      await _repo.refresh(widget.community.id, query: _query);
    } catch (_) {
      // The repository carries the error into the view state.
    }
  }

  /// _loadMore appends the next member page through the repository.
  Future<void> _loadMore() =>
      _repo.loadMore(widget.community.id, query: _query);

  /// _loadProfiles resolves names/avatars through the repository.
  Future<void> _loadProfiles(Iterable<String> pubkeys) =>
      _repo.ensureProfiles(widget.community.id, pubkeys);

  /// _requestProfiles queues one visible row's pubkey and flushes the batch on a
  /// short timer, so scrolling builds one coalesced lookup instead of one RPC
  /// per row (perf).
  void _requestProfiles(String pubkey) {
    if (pubkey.isEmpty || _profiles.containsKey(pubkey)) {
      return;
    }
    _pendingProfiles.add(pubkey);
    _profileFlushTimer ??= Timer(
      const Duration(milliseconds: 30),
      _flushProfiles,
    );
  }

  void _flushProfiles() {
    _profileFlushTimer = null;
    if (_pendingProfiles.isEmpty) return;
    final pending = _pendingProfiles.toList();
    _pendingProfiles.clear();
    _loadProfiles(pending);
  }

  /// _openMember shows the shared member sheet, with this panel's folded data
  /// so the actions match the rows on screen and a successful action reloads
  /// the current page.
  Future<void> _openMember(Member member) => showMemberSheet(
    context,
    api: widget.api,
    community: widget.community.id,
    pubkey: member.pubkey,
    member: member,
    profile: _profiles[member.pubkey],
    roles: _roles,
    bans: _bans,
    onChanged: _load,
  );

  /// _roleById finds a folded role by its id in O(1).
  Role? _roleById(String id) => _roleMap[id];

  /// _groupFor builds one section header from its engine group id: "owner", a
  /// role id (hex), or "" for roleless members. The count comes from the
  /// engine's group summary, so a section spanning several pages still shows its
  /// full total (GUI-64).
  _MemberGroup _groupFor(AppLocalizations l, String id) {
    final count = _groupCounts[id] ?? 0;
    if (id == _ownerGroupId) {
      return _MemberGroup(label: l.owner, kind: _GroupKind.owner, count: count);
    }
    if (id.isEmpty) {
      return _MemberGroup(
        label: l.members,
        kind: _GroupKind.members,
        count: count,
      );
    }
    final role = _roleById(id);
    if (role == null) {
      // A role the client has not folded (e.g. a stale grant): show its key.
      return _MemberGroup(
        label: shortHex(id),
        kind: _GroupKind.members,
        count: count,
      );
    }
    return _MemberGroup(
      label: role.name.isEmpty ? shortHex(id) : role.name,
      kind: _GroupKind.role,
      role: role,
      count: count,
    );
  }

  Widget _buildGroupHeader(AppLocalizations l, _MemberGroup group) {
    // Symmetric vertical padding centers the label in its slot; the previous
    // 8/2 split pushed it toward the next group (the member rows themselves
    // carry 4px top/bottom).
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
      child: Row(
        children: [
          Container(width: 6, height: 12, color: group.color(context)),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              group.label,
              style: Theme.of(context).textTheme.labelLarge,
              overflow: TextOverflow.ellipsis,
            ),
          ),
          Text('${group.count}', style: Theme.of(context).textTheme.labelSmall),
        ],
      ),
    );
  }

  /// _buildEntries flattens the members and their section headers into one index
  /// list so the [ListView.builder] below can lazily build only the visible rows
  /// (perf). The engine returns members sorted by section with each member's
  /// group_id, so a header is emitted whenever the section changes; this stays
  /// correct while paging because sections are contiguous across pages (GUI-64).
  List<_MemberListEntry> _buildEntries(AppLocalizations l) {
    final entries = <_MemberListEntry>[];
    String? currentGroup;
    for (final member in _members) {
      if (member.groupId != currentGroup) {
        currentGroup = member.groupId;
        entries.add(_GroupHeaderEntry(_groupFor(l, currentGroup)));
      }
      entries.add(
        _MemberRowEntry(member, isOwner: currentGroup == _ownerGroupId),
      );
    }
    return entries;
  }

  /// _buildSearchField is the member search box. Typing commits a query after
  /// a pause and restarts paging from the first matching page (perf: a 100k
  /// community is never listed whole).
  Widget _buildSearchField(AppLocalizations l) {
    final theme = Theme.of(context);
    // The bar is borderless in every state; the global input theme's focus
    // border has to be overridden explicitly. Its background is the page's
    // surface, taking the same tint as a hovered chat message while focused.
    return ListenableBuilder(
      listenable: _searchFocus,
      builder: (context, _) => ColoredBox(
        key: const Key('members-search-bar'),
        color: _searchFocus.hasFocus
            ? theme.hoverColor
            : theme.colorScheme.surface,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(8, 8, 8, 4),
          child: TextField(
            key: const Key('members-search'),
            focusNode: _searchFocus,
            onChanged: _onSearchChanged,
            minLines: 1,
            maxLines: 1,
            decoration: InputDecoration(
              isDense: true,
              hintText: l.searchMembers,
              prefixIcon: Padding(
                padding: EdgeInsetsGeometry.only(bottom: 13),
                child: const Icon(Icons.search, size: 18),
              ),
              border: InputBorder.none,
              enabledBorder: InputBorder.none,
              focusedBorder: InputBorder.none,
              disabledBorder: InputBorder.none,
              errorBorder: InputBorder.none,
              focusedErrorBorder: InputBorder.none,
              filled: false,
            ),
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    if (_loading) {
      return LoadingStatus(label: l.loadingMembers);
    }
    if (_error != null) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(_error!, textAlign: TextAlign.center),
        ),
      );
    }
    if (_entriesDirty) {
      _entries = _buildEntries(l);
      _entriesDirty = false;
    }
    return Column(
      children: [
        _buildSearchField(l),
        Expanded(
          child: _members.isEmpty
              ? Center(
                  child: Text(_query.isEmpty ? l.noMembers : l.noMemberResults),
                )
              : RefreshIndicator(
                  onRefresh: _load,
                  // The builder inflates only the visible window (plus Flutter's
                  // default cache extent), so a huge member list costs
                  // O(visible) to build (perf). A trailing spinner shows while
                  // the next page loads.
                  child: ListView.builder(
                    controller: _scroll,
                    itemCount: _entries.length + (_loadingMore ? 1 : 0),
                    itemBuilder: (context, index) {
                      if (index >= _entries.length) {
                        return Padding(
                          padding: const EdgeInsets.all(16),
                          child: Center(
                            child: LoadingStatus(
                              compact: true,
                              label: AppLocalizations.of(context).loadingMembers,
                            ),
                          ),
                        );
                      }
                      return _buildEntry(l, _entries[index]);
                    },
                  ),
                ),
        ),
      ],
    );
  }

  Widget _buildEntry(AppLocalizations l, _MemberListEntry entry) {
    switch (entry) {
      case _GroupHeaderEntry(:final group):
        return _buildGroupHeader(l, group);
      case _MemberRowEntry(:final member, :final isOwner):
        // Resolve the profile only when the row is built (i.e. scrolled into
        // view), so a large list never fetches every member's metadata (perf).
        _requestProfiles(member.pubkey);
        return _buildMemberRow(l, member, isOwner);
    }
  }

  Widget _buildMemberRow(AppLocalizations l, Member member, bool isOwner) {
    final banned = _bans.contains(member.pubkey);
    final statusParts = <String>[];
    if (banned) statusParts.add(l.banned);
    if (member.kicked) statusParts.add(l.kicked);
    if (member.timedOut) statusParts.add(l.timedOut);
    if (member.nickname.isNotEmpty) {
      statusParts.add('${l.nickname}: ${member.nickname}');
    }
    final status = statusParts.isEmpty ? null : statusParts.join(' · ');
    final roles = badgeRoles(member, _roles);
    final name = authorLabel(member.pubkey, _profiles[member.pubkey]);
    // NIP-24 kind-0 "bot" (GUI-44): the client-independent signal Armada's
    // Bot badge uses, distinct from a CORD-04 role named "bot".
    final bot = _profiles[member.pubkey]?.bot ?? false;
    // A hand-rolled row instead of ListTile: ListTile's vertical layout depends
    // on the line count, so a member with badges (a subtitle) centered its
    // avatar lower than a badge-less one, and `isThreeLine` added yet another
    // variant. A fixed vertical padding with top-aligned content gives every
    // member the same top gap regardless of badges.
    return InkWell(
      key: Key('member-row-${member.pubkey}'),
      onTap: () => _openMember(member),
      child: Padding(
        padding: const EdgeInsetsDirectional.fromSTEB(16, 4, 24, 4),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            UserAvatar(
              pubkey: member.pubkey,
              profile: _profiles[member.pubkey],
              radius: 14,
            ),
            const SizedBox(width: 16),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                mainAxisSize: MainAxisSize.min,
                children: [
                  Text(
                    name.name,
                    overflow: TextOverflow.ellipsis,
                    // The owner uses the theme's grayscale owner color
                    // (GUI-60); everyone else uses their most senior server
                    // role (GUI-41), or the muted roleless gray without one
                    // (GUI-52). A placeholder (npub) name is de-emphasized to
                    // normal weight.
                    style: TextStyle(
                      fontSize: 14,
                      color: memberNameColor(
                        context,
                        member,
                        _roles,
                        isOwner: isOwner,
                      ),
                      fontWeight: name.placeholder
                          ? FontWeight.normal
                          : FontWeight.bold,
                    ),
                  ),
                  // Presence is no longer shown (GUI-30); keep only the
                  // moderation state, which changes what clicking the member
                  // can do. The Bot and role badges (GUI-40/44) sit under the
                  // name, next to any moderation label.
                  if (status != null) Text(status),
                  if (bot || roles.isNotEmpty)
                    Padding(
                      padding: EdgeInsets.only(top: status == null ? 0 : 2),
                      child: Wrap(
                        spacing: 4,
                        runSpacing: 4,
                        children: [
                          if (bot)
                            BotBadge(
                              key: Key('bot-badge-${member.pubkey}'),
                              label: l.bot,
                            ),
                          for (final role in roles)
                            RoleBadge(
                              key: Key(
                                'role-badge-${member.pubkey}-${role.id}',
                              ),
                              role: role,
                              color: RoleColors.role(role),
                            ),
                        ],
                      ),
                    ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// _MemberListEntry is one row of the flattened member list: either a group
/// header or a member. Flattening lets [ListView.builder] build only the
/// visible rows instead of every row up front (perf).
sealed class _MemberListEntry {
  const _MemberListEntry();
}

class _GroupHeaderEntry extends _MemberListEntry {
  const _GroupHeaderEntry(this.group);

  final _MemberGroup group;
}

class _MemberRowEntry extends _MemberListEntry {
  const _MemberRowEntry(this.member, {required this.isOwner});

  final Member member;
  final bool isOwner;
}

/// _GroupKind selects a member group's header color at build time, so the theme
/// is read from the live context rather than captured when the list is built.
enum _GroupKind { owner, role, members }

/// _MemberGroup is one section of the member list (GUI-30): its header label,
/// kind, and total member count across all pages (GUI-64).
class _MemberGroup {
  const _MemberGroup({
    required this.label,
    required this.kind,
    required this.count,
    this.role,
  });

  final String label;
  final _GroupKind kind;
  final int count;

  /// The role this group represents, set only for [_GroupKind.role].
  final Role? role;

  /// color resolves the header accent for the current theme: owner is the
  /// theme grayscale (GUI-60), a role uses its CORD-04/palette color
  /// (GUI-41), and the leftover group uses the outline color.
  Color color(BuildContext context) {
    switch (kind) {
      case _GroupKind.owner:
        return AppTheme.owner(context);
      case _GroupKind.role:
        return RoleColors.role(role!);
      case _GroupKind.members:
        return AppTheme.members(context);
    }
  }
}
