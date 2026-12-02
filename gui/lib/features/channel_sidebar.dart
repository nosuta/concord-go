import 'dart:async';

import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/read_repository.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/channel_permissions_screen.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/connectivity_banner.dart';
import 'package:concord/features/call_session.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/notification_badge.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/unread_indicator.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/pb/event.pb.dart';

/// ChannelSidebar is a community's channel navigation: the list with unread
/// badges, create/edit/delete, sync status, and the connectivity banner. It has
/// no [Scaffold], so a host can use it as a permanent column (the app shell) or
/// wrap it in a screen/drawer.
class ChannelSidebar extends StatefulWidget {
  const ChannelSidebar({
    super.key,
    required this.api,
    required this.community,
    required this.selectedChannelId,
    required this.onSelect,
    this.onOpenThread,
    this.selectedThreadRoot,
    this.onJoinVoice,
    this.onChannelsLoaded,
    this.onUnreadChanged,
    this.mentionUnreadIds = const <String>{},
    this.onManage,
    this.onInvite,
    this.onMembers,
    this.onLeave,
  });

  final ConcordApi api;
  final Community community;

  /// The channel currently open in the content pane; its unread badge is
  /// suppressed. Null when no channel is selected.
  final String? selectedChannelId;

  /// Called when the user taps a channel.
  final ValueChanged<Channel> onSelect;

  /// Called when the user taps a followed thread under a channel: the shell
  /// selects [Channel] and opens the thread rooted at [Message].
  final void Function(Channel channel, Message root)? onOpenThread;

  /// The root id of the thread currently open in the content pane, so its
  /// followed-thread row shows the active bar and its unread clears.
  final String? selectedThreadRoot;

  /// Called when the user taps the call button of a channel with a live call.
  final ValueChanged<Channel>? onJoinVoice;

  /// Reports the channel list after each reload, so a host can label the
  /// merged feed without a second ChannelService.List call.
  final ValueChanged<List<Channel>>? onChannelsLoaded;

  /// Reports whether this community has any unread channel after each unread
  /// change, so the host's community rail can flag the open community live
  /// (GUI-54). Muting suppresses the flag, matching the badge suppression.
  final ValueChanged<bool>? onUnreadChanged;

  /// Ids of channels with an unread mention, for the red notification badge on
  /// the channel icon (GUI-95). The open channel's badge is suppressed like its
  /// unread mark.
  final Set<String> mentionUnreadIds;

  /// Optional staff navigation actions shown in the header menu.
  final VoidCallback? onManage;
  final VoidCallback? onInvite;
  final VoidCallback? onMembers;

  /// Called when the user picks "Leave community" from the header menu.
  final VoidCallback? onLeave;

  @override
  State<ChannelSidebar> createState() => ChannelSidebarState();
}

class ChannelSidebarState extends State<ChannelSidebar> {
  /// How many times to retry an empty channel list before showing "No channels".
  static const int _maxEmptyRetries = 20;

  /// Minimum gap between automatic full-sync recoveries for dropped live events.
  /// A drop that cannot be recovered (e.g. the client is offline) must not turn
  /// the 5s status poll into a stream of full syncs that starve the Web worker.
  static const Duration _dropRecoveryCooldown = Duration(seconds: 30);

  List<Channel> _channels = const <Channel>[];
  // _categories are the folded vsk 15 sidebar groups that came with the latest
  // channel list. A channel with a stale category id is simply not grouped.
  List<Category> _categories = const <Category>[];
  // _collapsed is session-scoped (like _muted): expanding a group is a view
  // preference, not protocol state, so it is not published or persisted.
  final Set<String> _collapsed = <String>{};
  // The flattened rows built for the last paint; the reorder callback maps its
  // flat indices through this list.
  List<_SidebarRow> _rows = const <_SidebarRow>[];
  bool _loading = true;
  String? _error;
  StreamSubscription<Event>? _events;
  Timer? _statusTimer;
  Timer? _reloadTimer;
  Timer? _retryTimer;
  int _emptyRetries = 0;
  int _dropped = 0;
  // _recoveringDrops keeps a status poll from stacking a second full sync on
  // one already in flight; _lastDropRecovery is the cooldown clock (GUI-12).
  bool _recoveringDrops = false;
  DateTime? _lastDropRecovery;
  SyncStatus? _status;
  bool _reconnecting = false;
  // _repo owns the channel list; the sidebar renders whatever it holds and asks
  // it to load/refresh. Concurrent refreshes are coalesced inside the
  // repository, so the sidebar no longer serialises them itself.
  ReadRepository<String, List<Channel>> get _repo =>
      ConcordData.of(widget.api).channels;
  // _unread holds channels with messages newer than the persisted read marker.
  final Set<String> _unread = <String>{};
  // _threadUnread holds followed threads (keyed channel/root) whose newest
  // reply is newer than the thread's persisted read marker.
  final Set<String> _threadUnread = <String>{};
  // _muted suppresses the unread badges (GUI-23). It is session-scoped: muting
  // is a UI convenience, not a protocol state, so it is not persisted yet.
  bool _muted = false;
  // _rolesV2 prefers per-channel vsk 14 overwrites over legacy channel-scoped
  // roles in the channel actions menu.
  bool _rolesV2 = false;
  // _permissions is the active account's server-wide standing, used to hide
  // staff actions the engine would reject (fail closed until it loads).
  CommunityPermissions _permissions = const CommunityPermissions(
    permissions: 0,
    owner: false,
  );
  // _voice maps a channel id to the authors with live CORD-07 presence. It is
  // seeded from ChannelService.List and kept fresh by Presence events (GUI-20).
  final Map<String, Set<String>> _voice = <String, Set<String>>{};

  /// _voiceProfiles resolves the kind-0 metadata of the members shown in a
  /// live channel's subtitle (their avatars), using the same rules as the call
  /// panel so a joined member is named and pictured everywhere.
  late final CallProfiles _voiceProfiles = CallProfiles(
    api: widget.api,
    community: widget.community,
  );

  @override
  void initState() {
    super.initState();
    // Render whatever the repository already holds (no RPC), then let it load:
    // ensure() skips the fetch when the value is fresh and refreshes behind the
    // list otherwise.
    _categories = widget.api.categoriesFor(widget.community.id);
    final cached = _repo.peek(widget.community.id);
    if (cached != null) {
      _channels = cached;
      _categories = widget.api.categoriesFor(widget.community.id);
      _seedUnread(cached);
      _seedVoice(cached);
      _loading = false;
    }
    _repo.addListener(_onRepoChanged);
    _voiceProfiles.addListener(_onVoiceProfilesChanged);
    // Kick the load off after the first frame: the repository notifies
    // synchronously when a request starts, and the listener calls back into the
    // host (onChannelsLoaded), which must not run during the host's build.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _loadChannels(silent: cached != null);
    });
    _loadPermissions();
    _events = widget.api
        .subscribe(community: widget.community.id)
        .listen(_onEvent, onError: _onStreamError);
    widget.api.addThreadSubsListener(_onThreadSubsChanged);
    _statusTimer = Timer.periodic(
      const Duration(seconds: 5),
      (_) => _pollStatus(),
    );
  }

  /// _loadChannels asks the repository to load or refresh the channel list. The
  /// result (and any background change) arrives through [_onRepoChanged].
  Future<void> _loadChannels({bool silent = false}) async {
    if (!silent && _channels.isEmpty) {
      setState(() {
        _loading = true;
        _error = null;
      });
    }
    try {
      await _repo.ensure(widget.community.id);
    } catch (_) {
      // The repository listener surfaces the error state.
    }
  }

  /// _loadPermissions reads the active account's standing so the sidebar can
  /// hide actions the engine would reject. A Roles v2 community also switches
  /// the channel editor to vsk 14 overwrites; a transient permissions miss (or
  /// an older engine) must not hide that editor when the folded roles already
  /// carry rank keys.
  Future<void> _loadPermissions() async {
    CommunityPermissions permissions;
    try {
      permissions = await widget.api.permissions(widget.community.id);
    } catch (_) {
      // Fail closed: staff actions stay hidden until the query succeeds.
      return;
    }
    var active = permissions.rolesV2;
    if (!active) {
      try {
        final roles = await widget.api.roles(widget.community.id);
        active = roles.any((role) => role.rank.isNotEmpty);
      } catch (_) {
        // A failed roles read leaves the editor hidden; the permissions above
        // still gate the other actions.
      }
    }
    if (!mounted) return;
    setState(() {
      _permissions = permissions;
      _rolesV2 = active;
    });
  }

  bool get _isStaff => _permissions.isStaff;

  bool get _canManageChannels => _permissions.can(PermBits.manageChannels);

  bool get _canManageRoles => _permissions.can(PermBits.manageRoles);

  bool get _canCreateInvite => _permissions.can(PermBits.createInvite);

  /// _onRepoChanged applies a repository update to the view. It runs for live  /// `put`s and for load/refresh completions alike, so the sidebar never holds
  /// its own fetching or freshness logic.
  void _onRepoChanged() {
    if (!mounted) return;
    final entry = _repo.entry(widget.community.id);
    if (entry == null || entry.status == ReadStatus.loading) return;
    final value = entry.value;
    if (value == null || entry.status == ReadStatus.error) {
      // A failed (re)load with no previous value is a hard error; with a value
      // it is a silent background failure that keeps the last good list.
      if (value == null) {
        setState(() {
          _error = '${entry.error}';
          _loading = false;
        });
      }
      return;
    }
    setState(() {
      _channels = value;
      // The real API refreshes this alongside the channel list; a fake may
      // expose categories independently. Either way they arrive together.
      _categories = widget.api.categoriesFor(widget.community.id);
      _seedUnread(value);
      _seedVoice(value);
      _loading = false;
      _error = null;
    });
    widget.onChannelsLoaded?.call(value);
    _notifyUnread();
    _refreshThreadUnread();
    if (value.isEmpty) {
      _scheduleRetry();
    } else {
      _emptyRetries = 0;
      _retryTimer?.cancel();
    }
  }

  @override
  void dispose() {
    _repo.removeListener(_onRepoChanged);
    _voiceProfiles.removeListener(_onVoiceProfilesChanged);
    _voiceProfiles.dispose();
    widget.api.removeThreadSubsListener(_onThreadSubsChanged);
    _events?.cancel();
    _statusTimer?.cancel();
    _reloadTimer?.cancel();
    _retryTimer?.cancel();
    super.dispose();
  }

  /// _pollStatus surfaces relay connectivity and dropped live events (GUI-12).
  /// A drop means the engine folded an event but a UI subscriber's buffer was
  /// full, so this view may have missed a change. Recovery is automatic: any
  /// drop triggers a full sync that re-folds every channel, so the list repairs
  /// itself without a manual "Sync now" button. The warning icon is only a
  /// transient signal (and a manual retry), not the sole recovery path.
  Future<void> _pollStatus() async {
    try {
      final status = await widget.api.status();
      if (!mounted) return;
      setState(() {
        _status = status;
        _dropped = status.droppedEvents;
      });
      if (status.droppedEvents > 0 &&
          !_recoveringDrops &&
          (_lastDropRecovery == null ||
              DateTime.now().difference(_lastDropRecovery!) >=
                  _dropRecoveryCooldown)) {
        _recoverDropped();
      }
    } catch (_) {
      // Status is advisory; ignore transient RPC failures.
    }
  }

  /// _reconnect restarts every community's live subscription and refreshes the
  /// status, then reloads this community's view.
  Future<void> _reconnect() async {
    setState(() => _reconnecting = true);
    try {
      await widget.api.reconnect();
      await _pollStatus();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.reconnect, '$error'))),
      );
    } finally {
      if (mounted) setState(() => _reconnecting = false);
    }
  }

  /// _recoverDropped re-folds every channel after live notifications were
  /// dropped, so a view made stale by a full UI buffer repairs itself without
  /// the user hunting for a button. The engine clears its cumulative drop
  /// counter when the pass starts, so a later status poll drops the badge; if
  /// the pass fails the next poll retries once the cooldown lapses.
  Future<void> _recoverDropped() async {
    if (_recoveringDrops) return;
    _recoveringDrops = true;
    _lastDropRecovery = DateTime.now();
    // Clear the badge immediately: the engine resets its counter as soon as
    // the pass starts, so the poll gets feedback even on a long sync.
    setState(() => _dropped = 0);
    try {
      await widget.api.syncCommunity(widget.community.id, full: true);
      if (!mounted) return;
      await _pollStatus();
      if (!mounted) return;
      // A full sync can publish a SyncEvent with Stored == 0 (the live
      // subscription already stored the wraps), which the event handler skips.
      // Reload explicitly so a view made stale by the dropped notification
      // actually picks up the re-folded state.
      await _reload();
    } catch (_) {
      // A later poll retries while the engine still reports drops.
    } finally {
      _recoveringDrops = false;
    }
  }

  void _onEvent(Event event) {
    switch (event.whichEvent()) {
      case Event_Event.message:
        _onMessage(Message.fromEvent(event.message));
      case Event_Event.threadReply:
        _onThreadReply(ThreadReply.fromEvent(event.threadReply));
      case Event_Event.presence:
        _onPresence(event.presence);
      case Event_Event.sync:
        // While the list is empty the 2s retry timer already drives reloads,
        // and each empty reload triggers a server-side sync that emits another
        // Sync event. Reloading on those would spin forever; let the retry own
        // the empty case.
        if (_awaitingChannels) return;
        // A sync that stored nothing carries no new channel data (a channel
        // catch-up now always announces completion); only reload for new wraps.
        if (event.sync.stored == 0) return;
        _scheduleReload();
      case Event_Event.ready:
      case Event_Event.edition:
      case Event_Event.refounded:
      case Event_Event.dissolved:
        _scheduleReload();
      default:
        break;
    }
  }

  /// _scheduleReload coalesces the burst of Edition/Sync events a first sync
  /// produces into a single reload. Reloading per event was O(n^2): each
  /// reload re-folded the whole control history, so a community with many
  /// channels took seconds to open.
  void _scheduleReload() {
    _reloadTimer?.cancel();
    _reloadTimer = Timer(const Duration(milliseconds: 300), () {
      if (!mounted) return;
      _reload(silent: true);
      // Control editions can change the active account's standing without
      // changing the channel list; refresh the affordance bits too so a
      // revoked role hides its actions (and a granted one reveals them).
      _loadPermissions();
    });
  }

  /// _onMessage flags a channel as unread when a live message arrives that the
  /// user has not seen (newer than its read marker) and is not viewing now.
  void _onMessage(Message message) {
    if (message.channel == widget.selectedChannelId) return;
    if (message.at <=
        widget.api.readMarker(widget.community.id, message.channel)) {
      return;
    }
    if (_unread.contains(message.channel)) return;
    setState(() => _unread.add(message.channel));
    _notifyUnread();
  }

  /// _onThreadReply flags a followed thread unread when a live reply arrives
  /// newer than the thread's read marker and the thread is not open now.
  void _onThreadReply(ThreadReply reply) {
    final sub = widget.api.threadSubscription(
      widget.community.id,
      reply.channel,
      reply.root,
    );
    if (sub == null) return;
    if (reply.root == widget.selectedThreadRoot) return;
    if (reply.at <= sub.readAt) return;
    final key = _threadKey(reply.channel, reply.root);
    if (_threadUnread.contains(key)) return;
    setState(() => _threadUnread.add(key));
  }

  /// _notifyUnread reports the current unread flag to the host so its community
  /// rail can update without a second channel listing (GUI-54). Muting hides the
  /// flag just as it hides the in-list badges.
  void _notifyUnread() {
    widget.onUnreadChanged?.call(!_muted && _unread.isNotEmpty);
  }

  /// _threadKey names one followed thread's unread entry within a channel.
  static String _threadKey(String channel, String root) => '$channel/$root';

  /// _onThreadSubsChanged rebuilds the followed-thread rows when the set changes
  /// (a subscribe/unsubscribe elsewhere, e.g. the thread's own button).
  void _onThreadSubsChanged() {
    if (!mounted) return;
    setState(() {});
    _refreshThreadUnread();
  }

  /// _refreshThreadUnread recomputes followed threads' unread state from the
  /// engine's thread summaries: a thread is unread when its newest reply is newer
  /// than the thread's persisted read marker.
  Future<void> _refreshThreadUnread() async {
    final subs = widget.api.threadSubscriptionsFor(widget.community.id);
    final byChannel = <String, List<ThreadSubscription>>{};
    for (final sub in subs) {
      (byChannel[sub.channel] ??= <ThreadSubscription>[]).add(sub);
    }
    final next = <String>{};
    for (final entry in byChannel.entries) {
      try {
        final summaries = await widget.api.threadSummaries(
          community: widget.community.id,
          channel: entry.key,
          roots: entry.value.map((sub) => sub.root).toList(),
        );
        for (final sub in entry.value) {
          final lastAt = summaries[sub.root]?.lastAt ?? 0;
          if (lastAt > sub.readAt) next.add(_threadKey(entry.key, sub.root));
        }
      } catch (_) {
        // Thread summaries are advisory; keep the previous badges on a miss.
      }
    }
    if (!mounted) return;
    setState(() {
      _threadUnread
        ..clear()
        ..addAll(next);
    });
  }

  /// _onPresence tracks the live CORD-07 call participants per channel so the
  /// sidebar can show a voice indicator and join affordance (GUI-20).
  void _onPresence(PresenceEvent presence) {
    if (!mounted) return;
    setState(() {
      final authors = _voice.putIfAbsent(presence.channel, () => <String>{});
      if (presence.joined) {
        authors.add(presence.author);
      } else {
        authors.remove(presence.author);
        if (authors.isEmpty) _voice.remove(presence.channel);
      }
    });
    if (presence.joined) _voiceProfiles.resolve(<String>[presence.author]);
  }

  /// _onVoiceProfilesChanged repaints the subtitle avatars once a member's
  /// kind-0 arrives.
  void _onVoiceProfilesChanged() {
    if (mounted) setState(() {});
  }

  void _onStreamError(Object error) {
    if (!mounted) return;
    setState(
      () => _error = AppLocalizations.of(context).eventStreamError('$error'),
    );
  }

  @override
  void didUpdateWidget(covariant ChannelSidebar oldWidget) {
    super.didUpdateWidget(oldWidget);
    // Opening a channel clears its badge; the timeline advances the read
    // marker so a later _seedUnread keeps it clear.
    final selected = widget.selectedChannelId;
    if (selected != null && selected != oldWidget.selectedChannelId) {
      _unread.remove(selected);
      _notifyUnread();
    }
    // Opening a followed thread clears its badge; its read marker advances on
    // open so a later refresh keeps it clear.
    final thread = widget.selectedThreadRoot;
    if (thread != null && thread != oldWidget.selectedThreadRoot) {
      _threadUnread.removeWhere((key) => key.endsWith('/$thread'));
    }
  }

  /// _seedUnread recomputes the unread set from the store: a channel is unread
  /// when its newest stored message is newer than the persisted read marker, or
  /// when it has never been opened here (no read marker at all). The latter
  /// mirrors the community rail's never-opened rule (GUI-67): on a fresh install
  /// the store holds no chat yet, so message timestamps alone would show no
  /// badges, and a channel the user has not visited should read as unread.
  /// GUI-26 stopped replaying history as MessageEvents, so live arrivals alone
  /// can no longer flag a channel that received messages while the app was
  /// closed.
  void _seedUnread(List<Channel> channels) {
    final next = <String>{};
    for (final channel in channels) {
      if (channel.id == widget.selectedChannelId) continue;
      final marker = widget.api.readMarker(widget.community.id, channel.id);
      if (marker == 0 || channel.lastMessageAt > marker) {
        next.add(channel.id);
      }
    }
    _unread
      ..clear()
      ..addAll(next);
  }

  /// _seedVoice rebuilds the live-call map from the channel list. Presence
  /// events that arrived before the list loaded are only in _voice, so merge
  /// rather than replace: the list may not yet reflect a just-joined call.
  void _seedVoice(List<Channel> channels) {
    final known = <String>{};
    for (final channel in channels) {
      known.add(channel.id);
      final authors = _voice.putIfAbsent(channel.id, () => <String>{});
      authors.addAll(channel.voiceParticipants);
      if (authors.isEmpty) _voice.remove(channel.id);
    }
    _voice.removeWhere((id, _) => !known.contains(id));
    _voiceProfiles.resolve(<String>[
      for (final authors in _voice.values) ...authors,
    ]);
  }

  Future<void> _reload({bool silent = false}) async {
    // The repository coalesces concurrent refreshes, so an event burst cannot
    // stack listChannels calls (GUI-27).
    if (!silent && _channels.isEmpty) {
      setState(() {
        _loading = true;
        _error = null;
      });
    }
    try {
      await _repo.refresh(widget.community.id);
    } catch (_) {
      // The repository listener surfaces the error state.
    }
  }

  /// _scheduleRetry reloads while the channel list is empty. Right after a
  /// join or NIP-07 login the session's Control Plane may not be folded yet,
  /// and the live Edition events may have fired before this widget subscribed,
  /// so the first load can stay empty. Retrying picks the channels up as soon
  /// as the Run loop has fetched them.
  void _scheduleRetry() {
    if (_emptyRetries >= _maxEmptyRetries) return;
    _emptyRetries++;
    _retryTimer?.cancel();
    _retryTimer = Timer(const Duration(seconds: 2), () {
      if (mounted) _reload(silent: true);
    });
  }

  /// _awaitingChannels is true while the list is empty but a retry is still
  /// pending, so the view shows a progress indicator instead of "No channels".
  bool get _awaitingChannels =>
      _channels.isEmpty &&
      _emptyRetries > 0 &&
      _emptyRetries < _maxEmptyRetries;

  /// _markAllRead advances every channel's read marker to now and clears the
  /// unread badges (GUI-23). A channel whose marker fails to persist keeps its
  /// badge so the user can retry.
  Future<void> _markAllRead() async {
    final now = DateTime.now().millisecondsSinceEpoch;
    final previouslyUnread = <String>{..._unread};
    setState(() => _unread.clear());
    for (final channel in _channels) {
      try {
        await widget.api.setReadMarker(
          community: widget.community.id,
          channel: channel.id,
          at: now,
        );
      } catch (_) {
        if (!mounted) return;
        setState(() {
          if (previouslyUnread.contains(channel.id)) _unread.add(channel.id);
        });
      }
    }
    if (mounted) _notifyUnread();
  }

  /// _toggleMute flips the unread-badge suppression (GUI-23). Muting is
  /// session-scoped: it hides badges without changing the stored read markers,
  /// so unmuting brings the pending ones back.
  void _toggleMute() {
    setState(() => _muted = !_muted);
    _notifyUnread();
  }

  Future<void> _createChannel({String categoryId = ''}) async {
    final l = AppLocalizations.of(context);
    final controller = TextEditingController();
    var private = false;
    var forum = false;
    var selectedCategory = categoryId;
    final draft =
        await showDialog<
          ({String name, bool private, bool forum, String category})
        >(
          context: context,
          builder: (context) => StatefulBuilder(
            builder: (context, setDialogState) => AlertDialog(
              title: Text(l.newChannel),
              content: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  TextField(
                    key: const Key('channel-name-input'),
                    controller: controller,
                    autofocus: true,
                    decoration: InputDecoration(labelText: l.name),
                    onSubmitted: (value) => Navigator.of(context).pop((
                      name: value,
                      private: private,
                      forum: forum,
                      category: selectedCategory,
                    )),
                  ),
                  SwitchListTile(
                    key: const Key('channel-private-input'),
                    contentPadding: EdgeInsets.zero,
                    title: Text(l.private),
                    value: private,
                    onChanged: (value) => setDialogState(() => private = value),
                  ),
                  SwitchListTile(
                    key: const Key('channel-forum-input'),
                    contentPadding: EdgeInsets.zero,
                    title: Text(l.forum),
                    value: forum,
                    onChanged: (value) => setDialogState(() => forum = value),
                  ),
                  if (_categories.isNotEmpty)
                    DropdownButtonFormField<String>(
                      key: const Key('channel-category-input'),
                      initialValue: selectedCategory,
                      decoration: InputDecoration(labelText: l.category),
                      items: [
                        DropdownMenuItem<String>(
                          value: '',
                          child: Text(l.noCategory),
                        ),
                        for (final category in _categories)
                          DropdownMenuItem<String>(
                            value: category.id,
                            child: Text(category.displayName),
                          ),
                      ],
                      onChanged: (value) =>
                          setDialogState(() => selectedCategory = value ?? ''),
                    ),
                ],
              ),
              actions: [
                TextButton(
                  onPressed: () => Navigator.of(context).pop(),
                  child: Text(l.cancel),
                ),
                FilledButton(
                  key: const Key('channel-create-confirm'),
                  onPressed: () => Navigator.of(context).pop((
                    name: controller.text.trim(),
                    private: private,
                    forum: forum,
                    category: selectedCategory,
                  )),
                  child: Text(l.create),
                ),
              ],
            ),
          ),
        );
    if (draft == null || draft.name.isEmpty) return;
    try {
      final created = await widget.api.createChannel(
        community: widget.community.id,
        name: draft.name,
        private: draft.private,
        view: draft.forum ? 'forum' : '',
        category: draft.category,
      );
      // A just-created channel has never been opened, but it is empty and the
      // author owns it: mark it read so it does not start unread (GUI-70).
      await widget.api.setReadMarker(
        community: widget.community.id,
        channel: created.id,
        at: DateTime.now().millisecondsSinceEpoch,
      );
      await _reload();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.createChannelFailed('$error'))));
    }
  }

  /// _openChannelPermissions edits the channel's vsk 14 overwrites (Roles v2
  /// only). Server roles provide the baseline; each override affects this
  /// channel alone.
  Future<void> _openChannelPermissions(Channel channel) async {
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => ChannelPermissionsScreen(
          api: widget.api,
          community: widget.community,
          channel: channel,
        ),
      ),
    );
    if (mounted) await _reload();
  }

  Future<void> _editChannel(Channel channel) async {
    final l = AppLocalizations.of(context);
    final name = TextEditingController(text: channel.name);
    var forum = channel.isForum;
    var selectedCategory = _categoryIdOf(channel);
    var inheritCategory = channel.syncCategory.isNotEmpty;
    final saved = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => StatefulBuilder(
        builder: (context, setDialogState) => AlertDialog(
          title: Text(l.editChannel),
          content: SingleChildScrollView(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                TextField(
                  controller: name,
                  decoration: InputDecoration(labelText: l.name),
                ),
                SwitchListTile(
                  key: const Key('channel-forum-edit'),
                  contentPadding: EdgeInsets.zero,
                  title: Text(l.forum),
                  value: forum,
                  onChanged: (value) => setDialogState(() => forum = value),
                ),
                if (_categories.isNotEmpty)
                  DropdownButtonFormField<String>(
                    key: const Key('channel-category-edit'),
                    initialValue: selectedCategory,
                    decoration: InputDecoration(labelText: l.category),
                    items: [
                      DropdownMenuItem<String>(
                        value: '',
                        child: Text(l.noCategory),
                      ),
                      for (final category in _categories)
                        DropdownMenuItem<String>(
                          value: category.id,
                          child: Text(category.displayName),
                        ),
                    ],
                    onChanged: (value) =>
                        setDialogState(() => selectedCategory = value ?? ''),
                  ),
                if (_rolesV2 && _categories.isNotEmpty)
                  SwitchListTile(
                    key: const Key('channel-inherit-category'),
                    contentPadding: EdgeInsets.zero,
                    title: Text(l.channelInheritCategory),
                    subtitle: Text(l.channelInheritCategoryHint),
                    value: inheritCategory && selectedCategory.isNotEmpty,
                    onChanged: selectedCategory.isEmpty
                        ? null
                        : (value) =>
                              setDialogState(() => inheritCategory = value),
                  ),
                const Divider(),
                _securitySection(l, channel, setDialogState, dialogContext),
              ],
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.of(dialogContext).pop(false),
              child: Text(l.cancel),
            ),
            FilledButton(
              onPressed: () => Navigator.of(dialogContext).pop(true),
              child: Text(l.save),
            ),
          ],
        ),
      ),
    );
    final newName = name.text.trim();
    name.dispose();
    if (saved != true) return;
    try {
      // Only a change to the hint is written, so a rename from a client that
      // has no forum support never adds or removes a "view" field. Visibility
      // is not edited here: a conversion is a key rotation, offered as an
      // explicit action.
      final view = forum == channel.isForum ? '' : (forum ? 'forum' : 'chat');
      await widget.api.updateChannel(
        community: widget.community.id,
        channel: channel.id,
        name: newName,
        private: channel.private,
        view: view,
        // No categories in this community: don't publish a needless unset.
        category: _categories.isEmpty ? null : selectedCategory,
      );
      if (_rolesV2) {
        final sync = inheritCategory && selectedCategory.isNotEmpty
            ? selectedCategory
            : '';
        if (sync != channel.syncCategory) {
          await widget.api.setChannelSync(
            community: widget.community.id,
            channel: channel.id,
            category: sync,
          );
        }
      }
      await _reload();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.updateFailed('$error'))));
    }
  }

  Future<void> _deleteChannel(Channel channel) async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        content: Text(l.deleteChannelConfirm(channel.displayName)),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            style: FilledButton.styleFrom(
              backgroundColor: Theme.of(context).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.delete),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    try {
      await widget.api.deleteChannel(
        community: widget.community.id,
        channel: channel.id,
      );
      await _reload();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.deleteFailed('$error'))));
    }
  }

  /// _categoryDialog asks for a group name, used by both create and rename.
  /// The prompt widget owns its controller so the pop animation cannot reuse a
  /// disposed one.
  Future<String?> _categoryDialog({String initial = ''}) async {
    final result = await showDialog<String>(
      context: context,
      builder: (_) => _CategoryPromptDialog(initial: initial),
    );
    return result?.trim();
  }

  Future<void> _createCategory() async {
    final l = AppLocalizations.of(context);
    final name = await _categoryDialog();
    if (name == null || name.isEmpty) return;
    try {
      await widget.api.upsertCategory(
        community: widget.community.id,
        name: name,
      );
      await _reload();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.createChannelFailed('$error'))));
    }
  }

  Future<void> _editCategory(Category category) async {
    final l = AppLocalizations.of(context);
    final name = await _categoryDialog(initial: category.name);
    if (name == null || name.isEmpty || name == category.name) return;
    try {
      await widget.api.upsertCategory(
        community: widget.community.id,
        id: category.id,
        name: name,
      );
      await _reload();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.updateFailed('$error'))));
    }
  }

  Future<void> _deleteCategory(Category category) async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        content: Text(l.deleteCategoryConfirm(category.displayName)),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            style: FilledButton.styleFrom(
              backgroundColor: Theme.of(context).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.delete),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    try {
      await widget.api.deleteCategory(
        community: widget.community.id,
        category: category.id,
      );
      await _reload();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.deleteFailed('$error'))));
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        // A community with no CORD-02 §6 banner gets no banner area at all, so
        // the channel list is not pushed down by an empty placeholder (GUI-48).
        if (widget.community.banner != null)
          CommunityBanner(community: widget.community),
        _buildHeader(l),
        ConnectivityBanner(
          status: _status,
          onReconnect: _reconnect,
          reconnecting: _reconnecting,
        ),
        Expanded(child: _buildBody(l)),
      ],
    );
  }

  /// _buildVoiceParticipants is the subtitle of a live channel: a compact row
  /// of participant avatars plus a count for the rest (GUI-20).
  Widget _buildVoiceParticipants(List<String> authors) {
    const maxAvatars = 4;
    final shown = authors.take(maxAvatars).toList();
    return Padding(
      padding: const EdgeInsets.only(top: 4),
      child: Row(
        children: [
          for (final author in shown)
            Padding(
              padding: const EdgeInsets.only(right: 4),
              child: UserAvatar(
                pubkey: author,
                profile: _voiceProfiles.resolved[author],
                radius: 10,
              ),
            ),
          if (authors.length > shown.length)
            Text(
              '+${authors.length - shown.length}',
              style: Theme.of(context).textTheme.labelSmall,
            ),
        ],
      ),
    );
  }

  Widget _buildHeader(AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 8, 4, 8),
      child: Row(
        children: [
          Expanded(child: _buildCommunityMenu(l)),
          // Creating a Category moved to the footer's create sheet: the header
          // keeps only the community menu and the transient drop warning.
          // A drop is recovered automatically by the status poll (GUI-12);
          // the warning is a transient signal and a manual retry, not the only
          // way back to a fresh view.
          if (_dropped > 0)
            IconButton(
              icon: Badge.count(
                count: _dropped,
                child: const Icon(Icons.warning_amber),
              ),
              tooltip: l.droppedEvents(_dropped),
              onPressed: _recoverDropped,
            ),
        ],
      ),
    );
  }

  /// _buildCommunityMenu is the community header's icon-and-name affordance:
  /// tapping either opens the community menu (GUI-23): mark all read, community
  /// settings, invite, moderation, mute, and leave. Items whose host did not
  /// bind an action are omitted, so the same widget serves the app shell and
  /// the standalone channel list.
  Widget _buildCommunityMenu(AppLocalizations l) {
    final error = Theme.of(context).colorScheme.error;
    return PopupMenuButton<String>(
      key: const Key('community-menu'),
      tooltip: l.manage,
      position: PopupMenuPosition.under,
      onSelected: (value) {
        switch (value) {
          case 'mark-read':
            _markAllRead();
          case 'settings':
            widget.onManage?.call();
          case 'invite':
            widget.onInvite?.call();
          case 'moderation':
            widget.onMembers?.call();
          case 'mute':
            _toggleMute();
          case 'leave':
            widget.onLeave?.call();
        }
      },
      itemBuilder: (_) => [
        PopupMenuItem<String>(
          value: 'mark-read',
          enabled: _channels.isNotEmpty,
          child: Text(l.markAllRead),
        ),
        if (widget.onManage != null && _isStaff)
          PopupMenuItem<String>(
            value: 'settings',
            child: Text(l.communitySettings),
          ),
        if (widget.onInvite != null && _canCreateInvite)
          PopupMenuItem<String>(value: 'invite', child: Text(l.invitePeople)),
        if (widget.onMembers != null)
          PopupMenuItem<String>(value: 'moderation', child: Text(l.moderation)),
        PopupMenuItem<String>(
          value: 'mute',
          child: Text(_muted ? l.unmuteCommunity : l.muteCommunity),
        ),
        if (widget.onLeave != null) ...[
          const PopupMenuDivider(),
          PopupMenuItem<String>(
            value: 'leave',
            child: Text(l.leaveCommunity, style: TextStyle(color: error)),
          ),
        ],
      ],
      // The icon and name are the menu trigger, so the header carries no
      // separate overflow "…" button.
      child: Row(
        children: [
          CommunityIcon(community: widget.community, size: 28),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              widget.community.displayName,
              style: Theme.of(context).textTheme.titleMedium,
              overflow: TextOverflow.ellipsis,
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildBody(AppLocalizations l) {
    if (_loading || _awaitingChannels) {
      return LoadingStatus(label: l.loadingChannels);
    }
    if (_error != null) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(_error!, textAlign: TextAlign.center),
        ),
      );
    }
    // A community can have Categories before its first Channel arrives: keep
    // the list (and its create tiles) visible so a group is not hidden by the
    // empty-state message.
    if (_channels.isEmpty && _categories.isEmpty) {
      // Nothing yet: keep the create affordance reachable — the header no
      // longer carries a "new category" button, so the plus cannot live only in
      // the list's footer.
      return Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Expanded(child: Center(child: Text(l.noChannels))),
          _buildCreateButton(),
        ],
      );
    }
    _rows = _buildRows();
    // The navigation list stays dense so a community with many channels fits
    // without scrolling as much: Material 3's 56px one-line tile leaves too
    // much air between rows, so channel, category, and followed-thread rows
    // share a 40px floor. Typography and touch targets stay usable, and the
    // theme is scoped here so dialogs and other screens keep the default.
    return ListTileTheme.merge(
      minTileHeight: 40,
      minVerticalPadding: 0,
      child: RefreshIndicator(
        onRefresh: _reload,
        // ReorderableListView has no separators; the create tile is a
        // non-draggable footer. Category headers are rows too, but they carry
        // no drag listener, so only channel rows can be reordered (within one
        // group).
        child: ReorderableListView(
          buildDefaultDragHandles: false,
          padding: EdgeInsets.zero,
          footer: _buildCreateButton(),
          onReorderItem: _onReorderFlat,
          children: [
            for (var index = 0; index < _rows.length; index++)
              _buildRow(index, _rows[index], l),
          ],
        ),
      ),
    );
  }

  /// _buildCreateButton is the sidebar's create affordance: a bare plus,
  /// centred on its row, that asks whether to add a Channel or a Category
  /// ([_showCreateSheet]). It is the list's footer and, for an empty
  /// community, sits under the empty-state message — only one is mounted at a
  /// time, so both share the single key. It is hidden without MANAGE_CHANNELS.
  Widget _buildCreateButton() => _canManageChannels
      ? Center(
          child: IconButton(
            key: const Key('channel-new'),
            icon: const Icon(Icons.add),
            onPressed: _showCreateSheet,
          ),
        )
      : const SizedBox.shrink();

  /// _showCreateSheet asks what to add — a Channel or a Category — and runs the
  /// matching create dialog. It replaces the labelled "+ New channel" tile, so
  /// the footer is just a plus while both creates stay one tap away.
  Future<void> _showCreateSheet() async {
    if (!_canManageChannels) return;
    final l = AppLocalizations.of(context);
    final choice = await showModalBottomSheet<String>(
      context: context,
      builder: (sheetContext) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            ListTile(
              key: const Key('create-channel'),
              leading: const Icon(Icons.tag),
              title: Text(l.newChannel),
              onTap: () => Navigator.of(sheetContext).pop('channel'),
            ),
            ListTile(
              key: const Key('create-category'),
              leading: const Icon(Icons.create_new_folder_outlined),
              title: Text(l.newCategory),
              onTap: () => Navigator.of(sheetContext).pop('category'),
            ),
          ],
        ),
      ),
    );
    if (!mounted || choice == null) return;
    if (choice == 'channel') {
      await _createChannel();
    } else {
      await _createCategory();
    }
  }

  /// _categoryIdOf normalizes a stale grouping hint: a channel whose Category
  /// was deleted by another client is treated as belonging to no group.
  String _categoryIdOf(Channel channel) =>
      _categories.any((cat) => cat.id == channel.category)
      ? channel.category
      : '';

  /// _buildRows flattens the grouped list into ReorderableListView children.
  /// Channels that belong to no Category stand on their own above the first
  /// Category — there is no synthetic "uncategorized" group to expand or
  /// collapse. Without Categories the shape is a plain flat list.
  List<_SidebarRow> _buildRows() {
    if (_categories.isEmpty) {
      return [
        for (final channel in _channels)
          _SidebarRow(key: 'reorder-${channel.id}', channel: channel),
      ];
    }
    final rows = <_SidebarRow>[
      for (final channel in _channels.where((c) => _categoryIdOf(c).isEmpty))
        _SidebarRow(key: 'reorder-${channel.id}', channel: channel),
    ];
    for (final category in _categories) {
      rows.add(_SidebarRow(key: 'category-${category.id}', category: category));
      if (_collapsed.contains(category.id)) continue;
      rows.addAll([
        for (final channel in _channels.where(
          (c) => _categoryIdOf(c) == category.id,
        ))
          _SidebarRow(key: 'reorder-${channel.id}', channel: channel),
      ]);
    }
    return rows;
  }

  Widget _buildRow(int index, _SidebarRow row, AppLocalizations l) {
    if (row.category != null) return _buildCategoryHeader(row.category!, l);
    final channel = row.channel!;
    return KeyedSubtree(
      key: ValueKey(row.key),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          _buildChannelTile(index, channel, l),
          if (widget.onOpenThread != null)
            for (final sub in _threadsFor(channel.id))
              _buildThreadTile(channel, sub, l),
        ],
      ),
    );
  }

  /// _buildCategoryHeader is an Armada-style group label: a chevron to
  /// collapse, the name, and a staff menu for rename/delete/reorder. It is not
  /// a drag target, so dragging a channel cannot cross category boundaries.
  Widget _buildCategoryHeader(Category category, AppLocalizations l) {
    final expanded = !_collapsed.contains(category.id);
    final index = _categories.indexWhere((c) => c.id == category.id);
    final theme = Theme.of(context);
    return ListTile(
      key: Key('category-header-${category.id}'),
      leading: Icon(
        expanded ? Icons.keyboard_arrow_down : Icons.keyboard_arrow_right,
        size: 20,
      ),
      title: Text(
        category.displayName.toUpperCase(),
        style: theme.textTheme.labelMedium?.copyWith(
          letterSpacing: 1.1,
          color: theme.colorScheme.onSurface.withValues(alpha: 0.65),
        ),
      ),
      onTap: () => setState(() {
        if (expanded) {
          _collapsed.add(category.id);
        } else {
          _collapsed.remove(category.id);
        }
      }),
      trailing: _canManageChannels
          ? PopupMenuButton<String>(
              key: Key('category-menu-${category.id}'),
              tooltip: l.editCategory,
              onSelected: (value) {
                switch (value) {
                  case 'rename':
                    _editCategory(category);
                  case 'delete':
                    _deleteCategory(category);
                  case 'new-channel':
                    _createChannel(categoryId: category.id);
                  case 'up':
                    _moveCategory(category, -1);
                  case 'down':
                    _moveCategory(category, 1);
                }
              },
              itemBuilder: (_) => [
                PopupMenuItem<String>(
                  value: 'new-channel',
                  child: Text(l.newChannel),
                ),
                PopupMenuItem<String>(
                  value: 'rename',
                  child: Text(l.editCategory),
                ),
                PopupMenuItem<String>(
                  value: 'up',
                  enabled: index > 0,
                  child: Text(l.moveCategoryUp),
                ),
                PopupMenuItem<String>(
                  value: 'down',
                  enabled: index >= 0 && index < _categories.length - 1,
                  child: Text(l.moveCategoryDown),
                ),
                PopupMenuDivider(),
                PopupMenuItem<String>(
                  value: 'delete',
                  child: Text(
                    l.delete,
                    style: TextStyle(color: theme.colorScheme.error),
                  ),
                ),
              ],
            )
          : null,
    );
  }

  /// _buildChannelTile renders one draggable channel row. The channel name is
  /// the drag grip: a long-press starts the reorder, matching the community
  /// rail, and the explicit handle is gone. The unread/open mark is the shared
  /// left-edge indicator, the same shape as the community rail (GUI-70).
  Widget _buildChannelTile(int index, Channel channel, AppLocalizations l) {
    final unread = !_muted && _unread.contains(channel.id);
    final selected = channel.id == widget.selectedChannelId;
    // A muted or open channel shows no mention badge, mirroring the unread mark.
    final mentionUnread =
        !_muted && !selected && widget.mentionUnreadIds.contains(channel.id);
    final voice = _voice[channel.id] ?? const <String>{};
    final live = voice.isNotEmpty;
    final titleStyle = Theme.of(context).textTheme.labelLarge;
    return HoverBuilder(
      builder: (context, hovering) => Stack(
        children: [
          ListTile(
            key: Key('channel-${channel.id}'),
            // Selection is shown only by the left-edge bar: the tile must not
            // recolor its label or icon, so `selected` is left false.
            leading: BadgedIcon(
              showBadge: mentionUnread,
              badgeKey: Key('channel-mention-${channel.id}'),
              child: Icon(
                live
                    ? Icons.volume_up
                    : channel.private
                    ? Icons.lock
                    : channel.isForum
                    ? Icons.forum_outlined
                    : Icons.tag,
                color: live ? Theme.of(context).colorScheme.primary : null,
              ),
            ),
            title: ReorderableDelayedDragStartListener(
              index: index,
              key: Key('channel-drag-${channel.id}'),
              // Reordering is a Control write (MANAGE_CHANNELS); without it the
              // rows are static.
              enabled: _canManageChannels,
              // Fill the title slot so the whole name row is a drag target,
              // not just the glyphs.
              child: SizedBox(
                width: double.infinity,
                child: Text(
                  channel.displayName,
                  // A channel name sits one step below the tile default so a
                  // long list stays compact; unread keeps its bold weight.
                  style: titleStyle?.copyWith(
                    fontWeight: unread ? FontWeight.bold : null,
                  ),
                ),
              ),
            ),
            subtitle: live ? _buildVoiceParticipants(voice.toList()) : null,
            trailing: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                if (live &&
                    widget.onJoinVoice != null &&
                    channel.canInChannel(PermBits.connect))
                  IconButton(
                    key: Key('voice-join-${channel.id}'),
                    icon: const Icon(Icons.call, size: 18),
                    tooltip: l.joinCall,
                    onPressed: () => widget.onJoinVoice!(channel),
                  ),
                if (_canManageChannels)
                  HoverReveal(
                    visible: hovering,
                    child: PopupMenuButton<String>(
                      key: Key('channel-menu-${channel.id}'),
                      onSelected: (value) {
                        if (value == 'edit') {
                          _editChannel(channel);
                        } else if (value == 'privacy') {
                          _changeChannelPrivacy(
                            channel,
                            private: !channel.private,
                          );
                        } else if (value == 'permissions') {
                          _openChannelPermissions(channel);
                        } else if (value == 'delete') {
                          _deleteChannel(channel);
                        }
                      },
                      itemBuilder: (_) => [
                        PopupMenuItem<String>(
                          value: 'edit',
                          child: Text(l.editChannel),
                        ),
                        if (_rolesV2 && _canManageRoles)
                          PopupMenuItem<String>(
                            value: 'permissions',
                            child: Text(l.channelPermissions),
                          ),
                        PopupMenuItem<String>(
                          value: 'privacy',
                          child: Text(
                            channel.private ? l.makePublic : l.makePrivate,
                          ),
                        ),
                        PopupMenuItem<String>(
                          value: 'delete',
                          child: Text(l.delete),
                        ),
                      ],
                    ),
                  ),
              ],
            ),
            onTap: () => widget.onSelect(channel),
            onLongPress: (!_canManageChannels || revealMenusOnHover())
                ? null
                : () => _showChannelActions(channel),
          ),
          // The mark is pinned to the row's left edge, matching the rail.
          Positioned(
            left: 0,
            top: 0,
            bottom: 0,
            child: UnreadIndicator(
              id: channel.id,
              prefix: 'channel',
              selected: selected,
              unread: unread,
              hovered: hovering,
            ),
          ),
        ],
      ),
    );
  }

  /// _threadsFor returns the community's followed threads under [channelId],
  /// oldest thread first.
  List<ThreadSubscription> _threadsFor(String channelId) {
    return widget.api
        .threadSubscriptionsFor(widget.community.id)
        .where((sub) => sub.channel == channelId)
        .toList()
      ..sort((a, b) => a.rootAt.compareTo(b.rootAt));
  }

  /// _buildThreadTile renders one followed thread under its channel: an indented
  /// row with the thread icon, the root's title, an unread mark, and a tap that
  /// opens the thread. It is not part of the channel reorder.
  Widget _buildThreadTile(
    Channel channel,
    ThreadSubscription sub,
    AppLocalizations l,
  ) {
    final unread =
        !_muted && _threadUnread.contains(_threadKey(channel.id, sub.root));
    final selected = sub.root == widget.selectedThreadRoot;
    return HoverBuilder(
      builder: (context, hovering) => Stack(
        children: [
          ListTile(
            key: Key('thread-sub-${sub.root}'),
            contentPadding: const EdgeInsets.only(left: 44, right: 12),
            leading: const Icon(Icons.forum_outlined, size: 18),
            title: Text(
              sub.title.isEmpty ? l.threadRootDeleted : sub.title,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: unread
                  ? const TextStyle(fontWeight: FontWeight.bold)
                  : null,
            ),
            onTap: () => _openThread(channel, sub),
          ),
          Positioned(
            left: 0,
            top: 0,
            bottom: 0,
            child: UnreadIndicator(
              id: sub.root,
              prefix: 'thread',
              selected: selected,
              unread: unread,
              hovered: hovering,
            ),
          ),
        ],
      ),
    );
  }

  /// _openThread resolves the followed thread's root message (falling back to the
  /// stored breadcrumb) and asks the host to open it for [channel].
  Future<void> _openThread(Channel channel, ThreadSubscription sub) async {
    Message? root;
    try {
      root = await widget.api.messageById(
        community: widget.community.id,
        channel: channel.id,
        id: sub.root,
      );
    } catch (_) {
      // Fall back to the stored breadcrumb below.
    }
    root ??= Message(
      community: widget.community.id,
      channel: channel.id,
      author: sub.rootAuthor,
      content: sub.title,
      at: sub.rootAt,
      expiresAt: 0,
      id: sub.root,
    );
    widget.onOpenThread?.call(channel, root);
  }

  /// _onReorderFlat maps a drag between flattened rows back to a channel move.
  /// Category headers are not drag targets; a drop into a different group is
  /// ignored (the group of a channel is changed through its edit dialog).
  Future<void> _onReorderFlat(int oldIndex, int newIndex) async {
    if (!_canManageChannels) return;
    if (newIndex == oldIndex ||
        oldIndex >= _rows.length ||
        newIndex >= _rows.length) {
      return;
    }
    final oldRow = _rows[oldIndex];
    final newRow = _rows[newIndex];
    final moved = oldRow.channel;
    final target = newRow.channel;
    if (moved == null || target == null || moved.id == target.id) return;
    if (_categoryIdOf(moved) != _categoryIdOf(target)) return;
    final previous = List<Channel>.of(_channels);
    final from = previous.indexWhere((c) => c.id == moved.id);
    if (from < 0) return;
    final next = List<Channel>.of(previous)..removeAt(from);
    var to = next.indexWhere((c) => c.id == target.id);
    if (to < 0) return;
    if (newIndex > oldIndex) to += 1;
    next.insert(to.clamp(0, next.length), moved);
    await _applyReorder(previous, next, moved);
  }

  /// _applyReorder paints the move optimistically, asks the engine to mint a
  /// fractional index between the new neighbours, and reverts on failure (for
  /// example when the actor lacks MANAGE_CHANNELS).
  Future<void> _applyReorder(
    List<Channel> previous,
    List<Channel> next,
    Channel moved,
  ) async {
    setState(() => _channels = next);
    final at = next.indexWhere((c) => c.id == moved.id);
    final beforeId = at > 0 ? next[at - 1].id : '';
    final afterId = at + 1 < next.length ? next[at + 1].id : '';
    try {
      await widget.api.moveChannel(
        community: widget.community.id,
        channel: moved.id,
        before: beforeId,
        after: afterId,
      );
      await _reload(silent: true);
    } catch (error) {
      if (!mounted) return;
      setState(() => _channels = previous);
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.reorderChannels, '$error'))),
      );
    }
  }

  Future<void> _moveCategory(Category category, int delta) async {
    final index = _categories.indexWhere((c) => c.id == category.id);
    if (index < 0) return;
    final before = delta < 0
        ? (index >= 2 ? _categories[index - 2].id : '')
        : _categories[index + 1].id;
    final after = delta < 0
        ? _categories[index - 1].id
        : (index + 2 < _categories.length ? _categories[index + 2].id : '');
    try {
      await widget.api.moveCategory(
        community: widget.community.id,
        category: category.id,
        before: before,
        after: after,
      );
      await _reload();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.reorderChannels, '$error'))),
      );
    }
  }

  /// _showChannelActions is the touch-platform context menu for a channel row:
  /// a bottom sheet over the same edit/delete actions as the hover menu
  /// (GUI-31).
  Future<void> _showChannelActions(Channel channel) async {
    if (!_canManageChannels) return;
    final l = AppLocalizations.of(context);
    await showModalBottomSheet<void>(
      context: context,
      builder: (sheetContext) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            ListTile(
              key: const Key('channel-actions-edit'),
              leading: const Icon(Icons.edit_outlined),
              title: Text(l.editChannel),
              onTap: () {
                Navigator.of(sheetContext).pop();
                _editChannel(channel);
              },
            ),
            if (_rolesV2 && _canManageRoles)
              ListTile(
                key: const Key('channel-actions-permissions'),
                leading: const Icon(Icons.shield_outlined),
                title: Text(l.channelPermissions),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _openChannelPermissions(channel);
                },
              ),
            ListTile(
              key: const Key('channel-actions-privacy'),
              leading: Icon(
                channel.private ? Icons.public : Icons.lock_outline,
              ),
              title: Text(channel.private ? l.makePublic : l.makePrivate),
              onTap: () {
                Navigator.of(sheetContext).pop();
                _changeChannelPrivacy(channel, private: !channel.private);
              },
            ),
            ListTile(
              leading: const Icon(Icons.delete_outline),
              title: Text(l.delete),
              onTap: () {
                Navigator.of(sheetContext).pop();
                _deleteChannel(channel);
              },
            ),
          ],
        ),
      ),
    );
  }

  /// _securitySection exposes the CORD-03 §1 / CORD-04 §8 channel-security
  /// operations next to the channel settings. It is read-only until the user
  /// acts; the engine re-checks every write's authority.
  Widget _securitySection(
    AppLocalizations l,
    Channel channel,
    void Function(void Function()) setDialogState,
    BuildContext dialogContext,
  ) {
    return FutureBuilder<(List<WriterEntry>, List<HeldPost>)>(
      key: const Key('channel-security'),
      future: _loadSecurity(channel),
      builder: (context, snapshot) {
        final writers = snapshot.data?.$1 ?? const <WriterEntry>[];
        final held = snapshot.data?.$2 ?? const <HeldPost>[];
        void refresh() => setDialogState(() {});
        return Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Align(
              alignment: Alignment.centerLeft,
              child: Text(
                l.channelSecurity,
                style: Theme.of(context).textTheme.titleSmall,
              ),
            ),
            Wrap(
              spacing: 4,
              children: [
                if (!channel.private)
                  TextButton(
                    key: const Key('channel-make-private'),
                    onPressed: () => _changeChannelPrivacy(
                      channel,
                      private: true,
                      dialogContext: dialogContext,
                    ),
                    child: Text(l.makePrivate),
                  ),
                if (channel.private)
                  TextButton(
                    key: const Key('channel-make-public'),
                    onPressed: () => _changeChannelPrivacy(
                      channel,
                      private: false,
                      dialogContext: dialogContext,
                    ),
                    child: Text(l.makePublic),
                  ),
                TextButton(
                  key: const Key('channel-restrict-writers'),
                  onPressed: () => _runSecurity(
                    () => widget.api.restrictChannelWriters(
                      widget.community.id,
                      channel.id,
                    ),
                  ),
                  child: Text(l.restrictWriters),
                ),
                TextButton(
                  key: const Key('channel-open-writers'),
                  onPressed: () => _runSecurity(
                    () => widget.api.openChannelWriters(
                      widget.community.id,
                      channel.id,
                    ),
                  ),
                  child: Text(l.openWriters),
                ),
                TextButton(
                  key: const Key('channel-backfill'),
                  onPressed: () async {
                    try {
                      final count = await widget.api.backfillChannelAccess(
                        widget.community.id,
                        channel.id,
                      );
                      if (!mounted) return;
                      ScaffoldMessenger.of(context).showSnackBar(
                        SnackBar(content: Text(l.deliveredCount(count))),
                      );
                    } catch (error) {
                      _securityError(context, error);
                    }
                  },
                  child: Text(l.backfillAccess),
                ),
                TextButton(
                  key: const Key('channel-stop-writer'),
                  onPressed: () => _stopWriter(l, channel),
                  child: Text(l.stopWriter),
                ),
              ],
            ),
            Text(
              '${l.writers}: ${writers.length}',
              style: Theme.of(context).textTheme.bodySmall,
            ),
            for (final writer in writers.take(5))
              Text(
                '${writer.kind} · ${writer.writer}',
                style: Theme.of(context).textTheme.bodySmall,
              ),
            Text(
              '${l.heldPosts}: ${held.length}',
              style: Theme.of(context).textTheme.bodySmall,
            ),
            for (final post in held.take(3))
              Text(
                post.content,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: Theme.of(context).textTheme.bodySmall,
              ),
            if (writers.isEmpty && held.isEmpty && snapshot.hasData)
              Text(l.noWriters, style: Theme.of(context).textTheme.bodySmall),
            TextButton(onPressed: refresh, child: Text(l.refresh)),
          ],
        );
      },
    );
  }

  Future<(List<WriterEntry>, List<HeldPost>)> _loadSecurity(
    Channel channel,
  ) async {
    final writers = await widget.api.channelWriters(
      widget.community.id,
      channel.id,
    );
    final held = await widget.api.heldPosts(widget.community.id, channel.id);
    return (writers, held);
  }

  Future<void> _runSecurity(Future<void> Function() action) async {
    try {
      await action();
    } catch (error) {
      if (!mounted) return;
      _securityError(context, error);
    }
  }

  /// _changeChannelPrivacy flips a Channel between the community-root plane
  /// and its own key (CORD-03 §2). A conversion rotates the key, so it is an
  /// explicit confirmed action rather than an edit-dialog switch; on success
  /// the list reloads and an open edit dialog closes.
  Future<void> _changeChannelPrivacy(
    Channel channel, {
    required bool private,
    BuildContext? dialogContext,
  }) async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (confirmContext) => AlertDialog(
        title: Text(private ? l.makePrivate : l.makePublic),
        content: Text(private ? l.makePrivateConfirm : l.makePublicConfirm),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(confirmContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            key: const Key('channel-privacy-confirm'),
            onPressed: () => Navigator.of(confirmContext).pop(true),
            child: Text(private ? l.makePrivate : l.makePublic),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    try {
      if (private) {
        await widget.api.makeChannelPrivate(widget.community.id, channel.id);
      } else {
        await widget.api.makeChannelPublic(
          widget.community.id,
          channel.id,
          channel.name,
        );
      }
      if (!mounted) return;
      await _reload();
      if (!mounted) return;
      if (dialogContext != null && dialogContext.mounted) {
        Navigator.of(dialogContext).pop(false);
      }
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(
            l.actionFailed(private ? l.makePrivate : l.makePublic, '$error'),
          ),
        ),
      );
    }
  }

  void _securityError(BuildContext context, Object error) {
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text('$error')));
  }

  Future<void> _stopWriter(AppLocalizations l, Channel channel) async {
    final member = await showDialog<String>(
      context: context,
      builder: (_) => _WriterPromptDialog(label: l.writerMember),
    );
    if (member == null || member.isEmpty) return;
    await _runSecurity(
      () => widget.api.stopWriter(
        community: widget.community.id,
        channel: channel.id,
        member: member,
        from: DateTime.now().millisecondsSinceEpoch,
      ),
    );
  }
}

/// One row of the flattened channel list: either a Category header or a
/// channel. A row never holds both, which keeps the reorder mapping
/// unambiguous; category-less channels are ordinary channel rows.
class _SidebarRow {
  const _SidebarRow({required this.key, this.category, this.channel});

  final String key;
  final Category? category;
  final Channel? channel;
}

/// _CategoryPromptDialog owns its controller so the pop animation never reuses
/// a disposed TextEditingController.
class _CategoryPromptDialog extends StatefulWidget {
  const _CategoryPromptDialog({required this.initial});

  final String initial;

  @override
  State<_CategoryPromptDialog> createState() => _CategoryPromptDialogState();
}

class _CategoryPromptDialogState extends State<_CategoryPromptDialog> {
  late final TextEditingController _controller;

  @override
  void initState() {
    super.initState();
    _controller = TextEditingController(text: widget.initial);
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return AlertDialog(
      title: Text(widget.initial.isEmpty ? l.newCategory : l.editCategory),
      content: TextField(
        key: const Key('category-name-input'),
        controller: _controller,
        autofocus: true,
        decoration: InputDecoration(labelText: l.name),
        onSubmitted: (value) => Navigator.of(context).pop(value.trim()),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          key: const Key('category-create-confirm'),
          onPressed: () => Navigator.of(context).pop(_controller.text.trim()),
          child: Text(l.save),
        ),
      ],
    );
  }
}

/// _WriterPromptDialog owns its controller so the pop animation never reuses
/// a disposed TextEditingController.
class _WriterPromptDialog extends StatefulWidget {
  const _WriterPromptDialog({required this.label});

  final String label;

  @override
  State<_WriterPromptDialog> createState() => _WriterPromptDialogState();
}

class _WriterPromptDialogState extends State<_WriterPromptDialog> {
  late final TextEditingController _controller;

  @override
  void initState() {
    super.initState();
    _controller = TextEditingController();
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return AlertDialog(
      title: Text(l.stopWriter),
      content: TextField(
        key: const Key('writer-member-field'),
        controller: _controller,
        autofocus: true,
        decoration: InputDecoration(labelText: widget.label),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          onPressed: () => Navigator.of(context).pop(_controller.text.trim()),
          child: Text(l.save),
        ),
      ],
    );
  }
}
