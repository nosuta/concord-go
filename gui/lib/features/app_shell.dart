import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/community_repository.dart';
import 'package:concord/data/inbox_repository.dart';
import 'package:concord/features/admin_screen.dart';
import 'package:concord/features/call_banner.dart';
import 'package:concord/features/call_panel.dart';
import 'package:concord/features/call_session.dart';
import 'package:concord/features/channel_sidebar.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/discover_screen.dart';
import 'package:concord/features/edit_profile_screen.dart';
import 'package:concord/features/feature_flags.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/inbox_screen.dart';
import 'package:concord/features/invite_route_dialog.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/members_panel.dart';
import 'package:concord/features/members_screen.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/notification_badge.dart';
import 'package:concord/features/onboarding_screen.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/profile_sheet.dart';
import 'package:concord/features/settings_screen.dart';
import 'package:concord/features/snappy_page_scroll_physics.dart';
import 'package:concord/features/thread_view.dart';
import 'package:concord/features/timeline_view.dart';
import 'package:concord/features/unread_indicator.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/nip07/nip07.dart';
import 'package:concord/pb/event.pb.dart';
import 'package:concord/version/release_notes.dart';

/// _quoteRefLine matches a standalone NIP-19 reference line (optionally
/// "nostr:"-prefixed), such as the nevent a NIP-C7 foreign quote puts at the top
/// of its content. The thread title skips these so it shows the author's own
/// words, not the quote target.
final RegExp _quoteRefLine = RegExp(
  r'^(nostr:)?n(event|addr|ote|profile|pub|sec)1[0-9a-z]+$',
);

/// threadTitle picks the thread header title from a root message's content: the
/// first non-empty line that is not a NIP-19/NIP-C7 quote reference, so a
/// foreign inline quote's `nostr:nevent1...` target line never becomes the
/// title (the quote block shows it instead). Falls back to that reference line,
/// then to [fallback] when there is no text.
@visibleForTesting
String threadTitle(String content, String fallback) {
  String? firstRef;
  for (final line in content.split('\n')) {
    final trimmed = line.trim();
    if (trimmed.isEmpty) continue;
    if (_quoteRefLine.hasMatch(trimmed)) {
      firstRef ??= trimmed;
      continue;
    }
    return trimmed;
  }
  return firstRef ?? fallback;
}

/// AppShell is the community workspace (GUI-19/GUI-32): a left community rail,
/// a channel sidebar, the message pane, and an optional member list.
///
/// Wide layouts show all four columns; narrow layouts keep the community rail
/// and channel list together and push a channel as a screen. The shell owns the
/// selected community and channel, and restores the last opened one on launch.
class AppShell extends StatefulWidget {
  const AppShell({
    super.key,
    required this.api,
    required this.onAccountChanged,
    required this.onThemeChanged,
    required this.onLocaleChanged,
    this.isNip07Available = nip07Available,
    this.getNip07PublicKey = nip07PublicKey,
    this.initialInvite,
    this.onInviteHandled,
  });

  final ConcordApi api;
  final VoidCallback onAccountChanged;
  final ValueChanged<String> onThemeChanged;
  final ValueChanged<String> onLocaleChanged;

  /// initialInvite is an invite link opened through a URL route. The shell
  /// resolves it and shows the join dialog once the community list has loaded.
  final String? initialInvite;

  /// onInviteHandled fires after the route dialog closes, so the app can clear
  /// the browser route and forget the pending link.
  final VoidCallback? onInviteHandled;

  /// Injected so widget tests can exercise the NIP-07 flow off the web without
  /// a browser extension; production uses the conditional-import defaults.
  final bool Function() isNip07Available;
  final Future<String?> Function() getNip07PublicKey;

  /// Below this width the shell switches to the narrow layout.
  static const double wideBreakpoint = 900;

  @override
  State<AppShell> createState() => _AppShellState();
}

class _AppShellState extends State<AppShell> {
  Community? _community;
  Channel? _selected;
  bool _showMembers = true;
  bool _loading = true;
  // _call is the single active CORD-07 call, or null when idle. The shell owns
  // it (not the inline CallPanel view) so navigating to another channel,
  // community, or the Inbox keeps the call running; the panel and the
  // account-bar status are two views of the same session (GUI-35/GUI-38).
  CallSession? _call;
  // _callMaximized gives the active call the whole content pane below the
  // header, hiding the timeline. It is a focused view of the same call, so
  // leaving, starting another call, or navigating away restores the inline
  // strip.
  bool _callMaximized = false;
  // _threadRoot is the message whose thread is open in the content pane, or null
  // for the channel timeline. Opening/closing a thread deliberately does NOT
  // touch _call: a call stays visible across chat and thread (THREADS_TODO §3.7).
  Message? _threadRoot;
  // _narrowPages pages the channel list and the chat in portrait layouts
  // (GUI-37): page 0 is the rail + channel list, page 1 the selected channel.
  final PageController _narrowPages = PageController();
  // _wide tracks the last laid-out width so callbacks (channel-loaded,
  // header actions) can branch on the layout without a MediaQuery lookup.
  bool _wide = true;
  // _narrowPage is the portrait PageView's current page (0 = list, 1 =
  // content), tracked so the Android system back can return to the list.
  int _narrowPage = 0;
  // The rail lives in CommunityRepository; _communities is a read-only view.
  CommunityRepository get _communityRepo =>
      ConcordData.of(widget.api).communities;
  List<Community> get _communities => _communityRepo.communities;
  // _liveUnread holds the open community's unread flag as reported by its
  // channel sidebar, which sees live messages. Communities that are not open
  // fall back to the store-derived snapshot from listCommunities (GUI-54).
  final Map<String, bool> _liveUnread = <String, bool>{};
  // _pendingChannelId is the channel to auto-select once the sidebar reports
  // the channel list (the restored last view, or empty for the first channel).
  String _pendingChannelId = '';
  // _pendingAnchorId/_pendingAnchorAt open the timeline at a specific message
  // (a mention jump, INBOX_TODO.md §5).
  String _pendingAnchorId = '';
  int _pendingAnchorAt = 0;
  StreamSubscription<Event>? _events;
  Timer? _reloadTimer;
  // _eventRetry backs the resilient engine-event subscription: if the stream
  // ever ends (a bridge deadline or a worker hiccup), re-subscribe so live
  // updates resume instead of dying silently (GUI-34).
  Timer? _eventRetry;
  // _inboxRefreshTimer coalesces the Inbox refreshes a burst of live events
  // triggers: without it every message issues one invites and one mentions RPC,
  // and each RPC competes with the engine on the single Web worker (RPC_TODO
  // R1). The dirty flags accumulate what a burst needs; the pass refreshes each
  // dirty part once.
  Timer? _inboxRefreshTimer;
  bool _inboxInvitesDirty = false;
  bool _inboxMentionsDirty = false;
  bool _inboxConversationsDirty = false;
  // _inbox is true when the shell shows the Inbox view rather than a
  // community. The Inbox view is also what an account with no communities sees:
  // there is no separate empty-state screen (GUI-77).
  bool _inbox = false;
  // _discover is true when the shell shows the Discover workspace (the rail's
  // Discover icon): a public-community directory in place of a joined
  // community's channel list and chat.
  bool _discover = false;
  // _discoverSection is the open Discover section. Communities is the only one
  // today; DiscoverSection is the extension point for Users/Plugins later.
  DiscoverSection _discoverSection = DiscoverSection.communities;
  // _workspaceChosen records whether the user picked a workspace this mount, so
  // the empty-account default (Discover, for onboarding) only applies once and
  // never overrides an explicit Inbox/community choice.
  bool _workspaceChosen = false;
  // Inbox (DM) state (GUI-84) lives in InboxRepository; these getters expose it.
  InboxRepository get _inboxRepo => ConcordData.of(widget.api).inbox;
  List<DmConversation> get _dmConversations => _inboxRepo.conversations;
  Map<String, Profile> get _dmProfiles => _inboxRepo.profiles;
  bool get _dmLoading => _inboxRepo.conversationsLoading;
  List<InboxInvite> get _inboxInvites => _inboxRepo.invites;
  List<InboxMention> get _inboxMentions => _inboxRepo.mentions;
  int get _mentionsReadAt => _inboxRepo.mentionsReadAt;
  String? _selectedDmPeer;
  // _inboxSystem selects the fixed system-message row instead of a DM thread.
  bool _inboxSystem = false;
  String? _selectedInviteId;
  bool _inboxMentionsSelected = false;
  // The newest bundled release version the user has seen.
  String _systemReadVersion = '';
  // _pendingInvite is the URL-route invite waiting to be presented. It is
  // cleared as soon as the dialog is opened so a rebuild cannot show it twice.
  String? _pendingInvite;
  // _invitePresenting guards against opening two route dialogs while the first
  // one resolves its bundle over the network.
  bool _invitePresenting = false;
  // _accountProfile is the active account's own kind-0 metadata, resolved once
  // per shell mount for the bottom-left account bar. Null while it is loading
  // or when the account has no metadata (the bar then shows the key shape and
  // the shortened npub).
  Profile? _accountProfile;

  /// _mentionsUnread reports whether any mention is newer than the read marker.
  bool get _mentionsUnread =>
      _inboxMentions.isNotEmpty && _inboxMentions.first.at > _mentionsReadAt;

  /// _systemUnread reports whether a newer bundled release note is unseen.
  bool get _systemUnread =>
      kReleaseNotes.isNotEmpty &&
      kReleaseNotes.first.version != _systemReadVersion;

  /// _inboxUnread reports whether any Inbox row is unread, for the rail dot. A
  /// muted conversation never contributes (like a muted channel).
  bool get _inboxUnread =>
      _dmConversations.any(
        (conversation) => conversation.unread && !conversation.muted,
      ) ||
      _inboxInvites.any((invite) => !invite.handled) ||
      _mentionsUnread ||
      _systemUnread;

  /// _mentionUnreadCommunities is the communities with a mention newer than
  /// their channel's read marker, for the rail's red notification badges
  /// (GUI-95). A mention in the channel the user is viewing right now is
  /// skipped: opening a channel clears its unread, and the rail must follow
  /// along without waiting for AppShell to rebuild after the timeline advances
  /// the marker.
  Set<String> get _mentionUnreadCommunities {
    final openCommunity = (_showInbox || _showDiscover) ? null : _community?.id;
    final openChannel = (_showInbox || _showDiscover) ? null : _selected?.id;
    final out = <String>{};
    for (final mention in _inboxMentions) {
      if (mention.community == openCommunity &&
          mention.channel == openChannel) {
        continue;
      }
      if (mention.at > _readMarker(mention.community, mention.channel)) {
        out.add(mention.community);
      }
    }
    return out;
  }

  /// _mentionUnreadChannels is the channels with a mention newer than their
  /// read marker, keyed by channel id, for the channel list's red notification
  /// badges (GUI-95). The open channel is skipped for the same reason as above.
  Set<String> get _mentionUnreadChannels {
    final openCommunity = (_showInbox || _showDiscover) ? null : _community?.id;
    final openChannel = (_showInbox || _showDiscover) ? null : _selected?.id;
    final out = <String>{};
    for (final mention in _inboxMentions) {
      if (mention.community == openCommunity &&
          mention.channel == openChannel) {
        continue;
      }
      if (mention.at > _readMarker(mention.community, mention.channel)) {
        out.add(mention.channel);
      }
    }
    return out;
  }

  /// _readMarker reads the persisted per-channel read marker. It is a thin
  /// wrapper over the API so the two mention-badge getters share one lookup.
  int _readMarker(String community, String channel) =>
      widget.api.readMarker(community, channel);

  /// _selectedInvite is the open invite, or null. Invites are keyed by their
  /// stable id (the link for a link invite, the community id for a Direct
  /// Invite), matching InboxList's selection key.
  InboxInvite? get _selectedInvite {
    final id = _selectedInviteId;
    if (id == null) return null;
    for (final invite in _inboxInvites) {
      if (invite.id == id) return invite;
    }
    return null;
  }

  /// _inviteProfile resolves the sender's profile for an invite card.
  Profile? _inviteProfile(InboxInvite? invite) {
    if (invite == null || invite.from.isEmpty) return null;
    return _dmProfiles[invite.from];
  }

  /// _selectedDmConversation is the open conversation's summary, or null.
  DmConversation? get _selectedDmConversation {
    final peer = _selectedDmPeer;
    if (peer == null) return null;
    for (final conversation in _dmConversations) {
      if (conversation.peer == peer) return conversation;
    }
    return null;
  }

  Future<void> _toggleDmMute(DmConversation conversation) async {
    try {
      await widget.api.setDmMuted(
        peer: conversation.peer,
        muted: !conversation.muted,
      );
    } catch (_) {}
    await _loadDmConversations();
  }

  Future<void> _toggleDmBlock(DmConversation conversation) async {
    try {
      await widget.api.blockDm(
        peer: conversation.peer,
        blocked: !conversation.blocked,
      );
    } catch (_) {}
    await _loadDmConversations();
  }

  /// _showInbox reports whether the shell should render the Inbox workspace: the user
  /// picked Inbox, or the account belongs to no community. The Inbox/DM feature
  /// is gated off by default; its code stays intact for restoration.
  bool get _showInbox =>
      inboxFeatureEnabled && !_discover && (_inbox || _community == null);

  /// _showDiscover reports whether the shell should render the Discover
  /// workspace instead of a community or the Inbox. Gated like the Inbox.
  bool get _showDiscover => discoverFeatureEnabled && _discover;

  @override
  void initState() {
    super.initState();
    _pendingInvite = widget.initialInvite;
    _pendingChannelId = widget.api.lastView.channel;
    // The rail renders whatever CommunityRepository holds and loads/refreshes
    // through it. Deferred to a post-frame callback because the repository
    // notifies synchronously when a request starts.
    _communityRepo.addListener(_onCommunitiesChanged);
    if (_communityRepo.communities.isNotEmpty) {
      _community = _resolveCommunity(_communityRepo.communities);
      _loading = false;
    }
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _communityRepo.ensure();
    });
    _inboxRepo.addListener(_onInboxChanged);
    // Deferred: the repository notifies synchronously when a request starts,
    // which must not run during this widget's build.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      // DM conversations belong to the gated Inbox workspace. Mentions and
      // invites still feed the community rail badges and invite cards.
      if (inboxFeatureEnabled) _inboxRepo.refreshConversations();
      _inboxRepo.refreshInvites();
      _inboxRepo.refreshMentions();
    });
    _loadSystemRead();
    _loadAccountProfile();
    _listenEvents();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _presentPendingInvite();
    });
  }

  /// _onInboxChanged rebuilds the rail and Inbox when the repository updates.
  void _onInboxChanged() {
    if (mounted) setState(() {});
  }

  /// _onCommunitiesChanged rebuilds the rail and resolves the open community.
  void _onCommunitiesChanged() {
    if (!mounted) return;
    final wasDiscover = _discover;
    setState(() {
      final list = _communityRepo.communities;
      // Keep the startup spinner while the first load is in flight and nothing
      // is cached, so an empty rail never flashes the Inbox before the
      // communities arrive. An empty list the engine has not confirmed yet (a
      // fresh store still fetching the Community List) is loading too, not an
      // account without communities.
      _loading =
          (_communityRepo.loading || _communityRepo.pending) && list.isEmpty;
      _community = _resolveCommunity(list);
      // With Discover enabled a fresh account lands on the public directory
      // rather than an empty Inbox; with both features gated off it sees the
      // community empty state instead. An explicit choice is never overridden.
      if (discoverFeatureEnabled &&
          !_workspaceChosen &&
          !_loading &&
          list.isEmpty) {
        _discover = true;
      }
    });
    // Portrait Discover opens straight on its content (the community cards),
    // not the dead-end section list. Only the transition into Discover triggers
    // this, so a later manual rail tap still lands on the list.
    if (discoverFeatureEnabled && !wasDiscover && _discover) {
      _showNarrowDiscover();
    }
    if (!_loading) _presentPendingInvite();
  }

  /// _presentPendingInvite opens the URL-route invite dialog once the shell has
  /// finished its first community load, so the card can tell whether the
  /// community is already joined. It is a no-op when there is no pending link
  /// or a dialog is already resolving.
  void _presentPendingInvite() {
    final link = _pendingInvite;
    if (link == null || link.isEmpty || _loading || _invitePresenting) return;
    _pendingInvite = null;
    _invitePresenting = true;
    WidgetsBinding.instance.addPostFrameCallback((_) async {
      if (!mounted) {
        _invitePresenting = false;
        return;
      }
      try {
        await showDialog<void>(
          context: context,
          builder: (_) => InviteRouteDialog(
            api: widget.api,
            link: link,
            isJoined: (community) =>
                _communities.any((entry) => entry.id == community),
            onJoin: _joinInviteFromCard,
            onOpen: _openCommunity,
          ),
        );
      } finally {
        _invitePresenting = false;
        widget.onInviteHandled?.call();
      }
    });
  }

  /// _loadSystemRead refreshes the seen release version for the system row.
  Future<void> _loadSystemRead() async {
    try {
      final version = await widget.api.getSystemRead();
      if (mounted) setState(() => _systemReadVersion = version);
    } catch (_) {}
  }

  /// _loadAccountProfile resolves the active account's own kind-0 metadata for
  /// the bottom-left account bar. The engine queries the configured relays and
  /// the account's outbox; a miss (or failure) leaves the bar on the key-shape
  /// placeholder and the shortened npub.
  Future<void> _loadAccountProfile() async {
    final account = widget.api.activeAccount;
    if (account.isEmpty) return;
    try {
      final profiles = await widget.api.profiles(pubkeys: <String>[account]);
      if (!mounted) return;
      setState(() => _accountProfile = profiles[account]);
    } catch (_) {
      // Best-effort; the bar keeps the placeholder on failure.
    }
  }

  /// _loadInboxMentions refreshes the cross-community mention box.
  Future<void> _loadInboxMentions() => _inboxRepo.refreshMentions();

  /// _loadInboxInvites refreshes the aggregated received invites.
  Future<void> _loadInboxInvites() => _inboxRepo.refreshInvites();

  /// _loadDmConversations refreshes the Inbox's DM conversation list.
  Future<void> _loadDmConversations() => _inboxRepo.refreshConversations();

  /// _scheduleInboxRefresh coalesces the Inbox refreshes that live events
  /// trigger. Live traffic arrives in bursts (one event per message), and each
  /// refresh is an RPC on the single Web worker, so the first request starts a
  /// short timer and every request before it fires folds its part into the one
  /// pass (RPC_TODO R1). A scheduled pass is a no-op once the shell is gone.
  void _scheduleInboxRefresh({
    bool invites = false,
    bool mentions = false,
    bool conversations = false,
  }) {
    _inboxInvitesDirty |= invites;
    _inboxMentionsDirty |= mentions;
    _inboxConversationsDirty |= conversations;
    _inboxRefreshTimer ??= Timer(const Duration(milliseconds: 300), () {
      _inboxRefreshTimer = null;
      final doInvites = _inboxInvitesDirty;
      final doMentions = _inboxMentionsDirty;
      final doConversations = _inboxConversationsDirty;
      _inboxInvitesDirty = false;
      _inboxMentionsDirty = false;
      _inboxConversationsDirty = false;
      if (!mounted) return;
      if (doConversations) _loadDmConversations();
      if (doInvites) _loadInboxInvites();
      if (doMentions) _loadInboxMentions();
    });
  }

  /// _selectDmPeer opens one DM conversation in the content pane.
  void _selectDmPeer(String peer) {
    setState(() {
      _selectedDmPeer = peer;
      _inboxSystem = false;
      _selectedInviteId = null;
      _inboxMentionsSelected = false;
    });
    _openNarrowContent();
  }

  /// _selectInboxSystem opens the fixed system-message row.
  void _selectInboxSystem() {
    setState(() {
      _inboxSystem = true;
      _selectedDmPeer = null;
      _selectedInviteId = null;
      _inboxMentionsSelected = false;
    });
    _openNarrowContent();
    _markSystemRead();
  }

  Future<void> _markSystemRead() async {
    if (kReleaseNotes.isEmpty) return;
    final version = kReleaseNotes.first.version;
    if (version == _systemReadVersion) return;
    try {
      await widget.api.markSystemRead(version);
    } catch (_) {}
    await _loadSystemRead();
  }

  /// _selectInvite opens an invite card and marks it handled, by its stable id.
  void _selectInvite(String id) {
    setState(() {
      _selectedInviteId = id;
      _selectedDmPeer = null;
      _inboxSystem = false;
      _inboxMentionsSelected = false;
    });
    _openNarrowContent();
    _markInviteHandled(id, true);
  }

  /// _selectInboxMentions opens the mention box and marks it read.
  void _selectInboxMentions() {
    setState(() {
      _inboxMentionsSelected = true;
      _selectedDmPeer = null;
      _inboxSystem = false;
      _selectedInviteId = null;
    });
    _openNarrowContent();
    _markMentionsRead();
  }

  Future<void> _markMentionsRead() => _inboxRepo.markMentionsRead();

  /// _openMention jumps to the community and channel a mention came from.
  void _openMention(InboxMention mention) {
    Community? target;
    for (final community in _communities) {
      if (community.id == mention.community) {
        target = community;
        break;
      }
    }
    if (target == null) return;
    setState(() {
      _inbox = false;
      _discover = false;
      _inboxMentionsSelected = false;
      _selectedDmPeer = null;
      _selectedInviteId = null;
      _inboxSystem = false;
      _community = target;
      _selected = null;
      _pendingChannelId = mention.channel;
      _pendingAnchorId = mention.id;
      _pendingAnchorAt = mention.at;
      _clearThread();
    });
    _persistLastView();
    _openNarrowContent();
  }

  Future<void> _markInviteHandled(String id, bool handled) =>
      _inboxRepo.markInviteHandled(id, handled);

  /// _joinInviteFromInbox joins a community from an Inbox invite card and
  /// switches to it, marking the invite handled. A Direct Invite (CORD-05 §6)
  /// carries its bundle locally; a link invite is resolved over the network.
  Future<void> _joinInviteFromInbox(InboxInvite invite) async {
    try {
      final String communityId;
      if (invite.kind == 'direct') {
        communityId = await widget.api.joinInboxInvite(id: invite.id);
      } else {
        communityId = (await widget.api.joinLink(invite.link)).id;
      }
      if (!mounted) return;
      await _markInviteHandled(invite.id, true);
      await _loadCommunities();
      for (final community in _communities) {
        if (community.id == communityId) {
          _afterJoin(community);
          break;
        }
      }
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.joinFailed('$error'))));
    }
  }

  /// _openNarrowContent advances the portrait PageView to the content page.
  void _openNarrowContent() {
    if (_wide) return;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _narrowPages.hasClients) {
        _narrowPages.animateToPage(
          1,
          duration: const Duration(milliseconds: 250),
          curve: Curves.easeOut,
        );
      }
    });
  }

  /// _showNarrowDiscover jumps the portrait Discover layout straight to its
  /// content page once the PageView is attached, so the community cards show
  /// from the first frame with no visible transition. It is a no-op in the wide
  /// layout, where the PageView is not built.
  void _showNarrowDiscover() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _narrowPages.hasClients) {
        _narrowPages.jumpToPage(1);
      }
    });
  }

  /// _listenEvents (re)opens the engine event stream. It re-subscribes when the
  /// stream ends or errors, so a transient bridge failure cannot leave the shell
  /// permanently without live updates.
  void _listenEvents() {
    _events?.cancel();
    _events = widget.api.subscribe().listen(
      _onEvent,
      onError: (_) => _resubscribe(),
      onDone: _resubscribe,
    );
  }

  void _resubscribe() {
    if (!mounted) return;
    _eventRetry?.cancel();
    _eventRetry = Timer(const Duration(seconds: 1), () {
      if (!mounted) return;
      _listenEvents();
      // The engine may have been rebuilt (a newer NIP-65 relay list does
      // that), so ReadyEvents for adopted memberships can land before the
      // new stream is open. Refresh the rail after re-subscribing as well.
      _loadCommunities();
    });
  }

  @override
  void dispose() {
    _communityRepo.removeListener(_onCommunitiesChanged);
    _inboxRepo.removeListener(_onInboxChanged);
    _events?.cancel();
    _eventRetry?.cancel();
    _reloadTimer?.cancel();
    _inboxRefreshTimer?.cancel();
    final call = _call;
    if (call != null) {
      // Announce the departure like the old inline panel did on unmount; the
      // media session is released by dispose().
      if (call.joined) {
        unawaited(
          widget.api.leaveCall(
            community: call.community.id,
            channel: call.channel.id,
          ),
        );
      }
      call.dispose();
    }
    _narrowPages.dispose();
    super.dispose();
  }

  void _onEvent(Event event) {
    switch (event.whichEvent()) {
      // Reload the rail when a session is adopted or its metadata changes.
      // Sync is deliberately not a trigger: an empty channel list makes the
      // sidebar sync, and reloading the whole community list on every Sync
      // closes a feedback loop that saturates the RPC channel on Web (GUI-27).
      case Event_Event.ready:
      case Event_Event.edition:
      case Event_Event.refounded:
      case Event_Event.dissolved:
        _reloadTimer?.cancel();
        _reloadTimer = Timer(const Duration(milliseconds: 300), () {
          if (mounted) _loadCommunities();
        });
      case Event_Event.message:
        // A message in a community that is not currently open flags it unread
        // on the rail. The open community's dot comes from its channel sidebar
        // instead. Only communities with an active Run deliver live messages,
        // which is exactly those opened at least once this session.
        if (event.message.community != _community?.id) {
          _setCommunityUnread(event.message.community, true);
        }
        // A chat message may carry an invite link or mention the account.
        _scheduleInboxRefresh(invites: true, mentions: true);
      case Event_Event.threadReply:
        // A threaded reply is channel activity: flag a non-open community and
        // refresh the mention box (THREADS_TODO §3.5).
        if (event.threadReply.community != _community?.id) {
          _setCommunityUnread(event.threadReply.community, true);
        }
        _scheduleInboxRefresh(mentions: true);
      case Event_Event.dm:
        // A DM refreshes the conversation list (unread/preview) and reloads the
        // open thread; it may also carry an invite link. Kept behind the Inbox
        // gate so a retired DM feature does not keep fetching DM state.
        if (inboxFeatureEnabled) {
          if (event.dm.peer == _selectedDmPeer) {
            _inboxRepo.refreshThread(event.dm.peer);
          }
          _scheduleInboxRefresh(conversations: true, invites: true);
        }
      case Event_Event.profiles:
        // The engine refreshed some actors' kind-0 metadata in the background;
        // re-resolve the ones the Inbox shows, and drop the profile-derived
        // static caches (reference cards, mention labels) so a mounted message
        // body repaints through profileCacheRevision.
        _inboxRepo.refreshProfiles(event.profiles.pubkeys);
        ReferencePreviewCache.invalidate(event.profiles.pubkeys);
        MentionLabelCache.invalidate(event.profiles.pubkeys);
      default:
        break;
    }
  }

  Future<void> _loadCommunities() => _communityRepo.refresh();

  /// _resolveCommunity keeps the open community when it still exists, otherwise
  /// restores the last opened one, otherwise falls back to the first.
  Community? _resolveCommunity(List<Community> communities) {
    final current = _community;
    if (current != null) {
      for (final community in communities) {
        if (community.id == current.id) return community;
      }
    }
    final lastId = widget.api.lastView.community;
    for (final community in communities) {
      if (community.id == lastId) return community;
    }
    return communities.isEmpty ? null : communities.first;
  }

  void _selectCommunity(Community community) {
    if (!_inbox && !_discover && _community?.id == community.id) return;
    // Reopen the channel last open in this community (its snapshot is cached),
    // falling back to the persisted last view and then the first channel. When
    // the channel list is cached we select synchronously, so the pane never
    // flashes a spinner while the sidebar reloads.
    var remembered = _communityRepo.lastChannel(community.id);
    if (remembered == null &&
        widget.api.lastView.community == community.id &&
        widget.api.lastView.channel.isNotEmpty) {
      remembered = widget.api.lastView.channel;
    }
    final cached = ConcordData.of(widget.api).channels.peek(community.id);
    Channel? picked;
    if (cached != null && cached.isNotEmpty) {
      picked = cached.firstWhere(
        (channel) => channel.id == remembered,
        orElse: () => cached.first,
      );
    }
    setState(() {
      _inbox = false;
      _discover = false;
      _workspaceChosen = true;
      _community = community;
      _selected = picked;
      _pendingChannelId = picked == null ? (remembered ?? '') : '';
      _callMaximized = false;
      _clearThread();
    });
    if (picked != null) {
      _communityRepo.putLastChannel(community.id, picked.id);
    }
    // The new community's channels load via the sidebar; an empty pending id
    // (nothing cached) lets it auto-select the remembered or first channel.
    _persistLastView();
    _showNarrowList();
  }

  /// _selectInbox switches the shell to the Inbox view (the rail's Inbox
  /// icon, or the fallback when the account belongs to no community).
  void _selectInbox() {
    if (_inbox && !_discover) return;
    setState(() {
      _inbox = true;
      _discover = false;
      _workspaceChosen = true;
    });
    _loadDmConversations();
    _loadInboxInvites();
    _loadInboxMentions();
    _showNarrowList();
  }

  /// _selectDiscover switches the shell to the Discover workspace (the rail's
  /// Discover icon).
  void _selectDiscover() {
    if (_discover) return;
    setState(() {
      _discover = true;
      _inbox = false;
      _workspaceChosen = true;
    });
    _showNarrowList();
  }

  /// _selectDiscoverSection picks the open section in the Discover workspace and,
  /// in portrait, pages to its content (the section list mirrors the channel
  /// list, so a tap should cross to the detail pane). Re-tapping the open
  /// section still crosses over, so the only section is one tap away.
  void _selectDiscoverSection(DiscoverSection section) {
    if (_discoverSection != section) {
      setState(() => _discoverSection = section);
    }
    _openNarrowContent();
  }

  /// _showNarrowList returns the portrait PageView to its first page (the rail
  /// and list), used when switching between a community and Inbox.
  void _showNarrowList() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _narrowPages.hasClients) _narrowPages.jumpToPage(0);
    });
  }

  /// _onReorderCommunities applies a rail drag optimistically, then asks the
  /// engine to mint a fractional order key in the self-encrypted Community
  /// List (CORD-02 §8). A failure reverts the rail. onReorderItem already
  /// adjusts newIndex for the removed item.
  Future<void> _onReorderCommunities(int oldIndex, int newIndex) async {
    if (newIndex == oldIndex) return;
    final previous = List<Community>.of(_communities);
    final moved = previous[oldIndex];
    final next = List<Community>.of(previous)
      ..removeAt(oldIndex)
      ..insert(newIndex, moved);
    _communityRepo.setCommunities(next);
    final beforeId = newIndex > 0 ? next[newIndex - 1].id : '';
    final afterId = newIndex + 1 < next.length ? next[newIndex + 1].id : '';
    try {
      await widget.api.moveCommunity(
        community: moved.id,
        before: beforeId,
        after: afterId,
      );
      await _loadCommunities();
    } catch (error) {
      if (!mounted) return;
      _communityRepo.setCommunities(previous);
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.reorderCommunities, '$error'))),
      );
    }
  }

  void _openSettings() {
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => SettingsScreen(
          api: widget.api,
          onThemeChanged: widget.onThemeChanged,
          onLocaleChanged: widget.onLocaleChanged,
        ),
      ),
    );
  }

  void _openCall() {
    final channel = _selected;
    if (channel == null) return;
    _openCallFor(channel);
  }

  /// _openCallFor starts a call for [channel] (GUI-35). It is used by the
  /// content-header call button and by the sidebar's voice join affordance; in
  /// portrait it also pages to the channel's chat (GUI-37). Starting a call
  /// while another is running ends the old one, and the shell keeps the session
  /// alive until the user explicitly leaves, so navigation does not drop it.
  void _openCallFor(Channel channel) {
    final community = _community;
    if (community == null) return;
    if (_selected?.id != channel.id) {
      setState(() => _selected = channel);
      _persistLastView();
    }
    final existing = _call;
    if (existing != null && existing.channel.id == channel.id) return;
    if (existing != null) unawaited(_endCall(existing));
    final session = CallSession(
      api: widget.api,
      community: community,
      channel: channel,
      localizations: () => AppLocalizations.of(context),
    );
    setState(() {
      _call = session;
      _callMaximized = false;
    });
    unawaited(session.start());
    _syncNarrowPage();
  }

  /// _leaveCall disconnects the active call and clears it from the shell.
  Future<void> _leaveCall() async {
    final session = _call;
    if (session == null) return;
    await _endCall(session);
    if (!mounted) return;
    setState(() {
      if (identical(_call, session)) _call = null;
      _callMaximized = false;
    });
  }

  /// _endCall leaves [session] and releases it. The disposed flag is only set
  /// after [CallSession.leave] completes: disposing a ChangeNotifier while its
  /// own leave is still notifying would throw.
  Future<void> _endCall(CallSession session) async {
    await session.leave();
    session.dispose();
  }

  /// _goToCall switches the shell back to the community/channel the active call
  /// belongs to, so the account-bar status doubles as a return affordance.
  void _goToCall() {
    final session = _call;
    if (session == null) return;
    Community? target;
    for (final community in _communities) {
      if (community.id == session.community.id) {
        target = community;
        break;
      }
    }
    if (target == null) return;
    setState(() {
      _inbox = false;
      _discover = false;
      _inboxMentionsSelected = false;
      _selectedDmPeer = null;
      _selectedInviteId = null;
      _inboxSystem = false;
      _community = target;
      _selected = session.channel;
      _pendingChannelId = '';
      _pendingAnchorId = '';
      _pendingAnchorAt = 0;
      _callMaximized = false;
      _clearThread();
    });
    _persistLastView();
    _syncNarrowPage();
  }

  /// _inCallFor reports whether [channel] in [community] is the active call.
  bool _inCallFor(Community community, Channel? channel) =>
      channel != null &&
      _call != null &&
      _call!.community.id == community.id &&
      _call!.channel.id == channel.id;

  /// _buildCallPanel wraps the call view when the user focused it, so the call
  /// fills the content pane while the content header (with its red end-call
  /// button) stays reachable. Unfocused, it stays a plain child above the
  /// timeline.
  Widget _buildCallPanel(Community community, {required bool maximized}) {
    final call = _call!;
    final panel = CallPanel(
      key: ValueKey('call-${community.id}/${call.channel.id}'),
      session: call,
      maximized: maximized,
      onToggleMaximize: _toggleCallMaximized,
    );
    return maximized ? Expanded(child: panel) : panel;
  }

  /// _toggleCallMaximized focuses the call view or restores the inline strip.
  void _toggleCallMaximized() {
    setState(() => _callMaximized = !_callMaximized);
  }

  /// _openThread shows a message's thread in the content pane (THREADS_TODO
  /// §3.2). It does not touch the active call, so Call View survives the
  /// switch; in portrait it pages to the content page.
  void _openThread(Message root) {
    if (_selected == null) return;
    setState(() => _threadRoot = root);
    if (!_wide) _syncNarrowPage();
  }

  /// _openThreadFromList opens a followed thread from the channel list: it first
  /// selects (wide) or opens (narrow) the channel, then shows the thread. Both
  /// channel handlers clear any open thread, so the new thread is opened after.
  void _openThreadFromList(Channel channel, Message root) {
    if (_wide) {
      _selectChannel(channel);
    } else {
      _openChannel(channel);
    }
    _openThread(root);
  }

  /// _closeThread returns the content pane to the channel timeline.
  void _closeThread() {
    if (_threadRoot == null) return;
    setState(() => _threadRoot = null);
  }

  /// _clearThread drops any open thread; callers hold the enclosing setState.
  void _clearThread() {
    _threadRoot = null;
  }

  /// _threadTitle labels the content header while a thread is open. It shows
  /// the author's own words, never a NIP-C7 quote reference (see [threadTitle]).
  String _threadTitle(AppLocalizations l, Message root) =>
      threadTitle(root.content, l.threadRootDeleted);

  /// _onChannelsLoaded auto-selects a channel the first time the list arrives
  /// (GUI-32/GUI-37): the restored last view, then the first channel. Both
  /// layouts select a channel so the chat is loaded from the start; narrow
  /// keeps the channel list on screen and pages to the chat on tap — except for
  /// a restored last view, which opens straight on the chat.
  void _onChannelsLoaded(List<Channel> channels) {
    if (!mounted) return;
    final selected = _selected;
    if (selected != null) {
      // Follow a background reload so a rename or a presentation-hint change
      // (the Forum switch, CORD-03 §2) reaches the open timeline without
      // reselecting the channel.
      for (final channel in channels) {
        if (channel.id == selected.id) {
          if (!identical(channel, selected)) {
            setState(() => _selected = channel);
          }
          return;
        }
      }
      // The open channel is no longer visible: List drops public channels whose
      // VIEW_CHANNEL was revoked (CORD-04 §8). Do not leave a denied timeline
      // open; fall back to the first channel the account may still see.
      if (channels.isEmpty) return;
      final pick = channels.first;
      setState(() {
        _selected = pick;
        _pendingChannelId = '';
        _clearThread();
      });
      final communityId = _community?.id;
      if (communityId != null) {
        _communityRepo.putLastChannel(communityId, pick.id);
      }
      _persistLastView();
      return;
    }
    if (channels.isEmpty) return;
    final restoredId = _pendingChannelId;
    Channel? pick;
    for (final channel in channels) {
      if (channel.id == restoredId) {
        pick = channel;
        break;
      }
    }
    // Only an actual last-view restore opens on the chat in portrait; a fresh
    // pick of the first channel leaves the user on the channel list.
    final restored = pick != null && restoredId.isNotEmpty;
    pick ??= channels.first;
    final communityId = _community?.id;
    setState(() {
      _selected = pick;
      _pendingChannelId = '';
      _clearThread();
    });
    if (communityId != null) {
      _communityRepo.putLastChannel(communityId, pick.id);
    }
    _persistLastView();
    if (restored) _restoreNarrowChat();
  }

  /// _restoreNarrowChat jumps the portrait layout straight to the restored
  /// chat once the PageView is attached, so relaunching the app shows the
  /// last-viewed channel's messages with no transition. It is a no-op in the
  /// wide layout, where the PageView is not built.
  void _restoreNarrowChat() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _narrowPages.hasClients) {
        _narrowPages.jumpToPage(1);
      }
    });
  }

  /// _persistLastView records the open community/channel so the shell restores
  /// it on the next launch (GUI-32).
  void _persistLastView() {
    final community = _community;
    if (community == null) return;
    unawaited(
      widget.api
          .setLastView(community: community.id, channel: _selected?.id ?? '')
          .catchError((Object _) {}),
    );
  }

  void _selectChannel(Channel channel) {
    setState(() {
      _selected = channel;
      _pendingAnchorId = '';
      _pendingAnchorAt = 0;
      _callMaximized = false;
      _clearThread();
    });
    final community = _community;
    if (community != null) {
      _communityRepo.putLastChannel(community.id, channel.id);
    }
    _persistLastView();
  }

  Future<void> _createCommunity() async {
    final l = AppLocalizations.of(context);
    final result = await showDialog<_NewCommunityResult>(
      context: context,
      builder: (_) =>
          _CreateCommunityDialog(outboxRelays: widget.api.settings.relays),
    );
    if (result == null || result.name.isEmpty) return;
    await _guarded(() async {
      final created = await widget.api.createCommunity(
        name: result.name,
        relays: result.relays,
      );
      // Creating from the Inbox view switches to the new community.
      _selectCommunity(created);
    }, l.createCommunity);
  }

  Future<void> _joinCommunity() async {
    final l = AppLocalizations.of(context);
    final link = await _promptText(
      title: l.joinCommunity,
      label: l.inviteLink,
      action: l.join,
      hint: 'https://…/invite/<naddr>#<fragment>',
    );
    if (link == null || link.isEmpty) return;
    await _guarded(() async {
      final joined = await widget.api.joinLink(link);
      // Joining from the Inbox view switches to the new community.
      _selectCommunity(joined);
    }, l.joinCommunity);
  }

  /// _joinInviteFromCard joins a community from a chat invite card and switches
  /// to it, so the rail and message pane follow the join (GUI-58).
  Future<void> _joinInviteFromCard(String link) async {
    final joined = await widget.api.joinLink(link);
    if (!mounted) return;
    _afterJoin(joined);
    // The optimistic rail update above is enough to switch to the community at
    // once; a full rail refresh can take seconds on a cold relay and must not
    // keep the join dialog (and the user) waiting.
    unawaited(_loadCommunities());
  }

  /// _afterJoin adds a freshly joined community to the rail and switches to it.
  void _afterJoin(Community joined) {
    if (!_communities.any((entry) => entry.id == joined.id)) {
      _communityRepo.setCommunities(<Community>[..._communities, joined]);
    }
    _selectCommunity(joined);
  }

  /// _openCommunity switches to an already-joined community referenced by an
  /// invite card (GUI-58).
  Future<void> _openCommunity(String communityId) async {
    for (final community in _communities) {
      if (community.id == communityId) {
        _selectCommunity(community);
        return;
      }
    }
  }

  Future<void> _leaveCommunity() async {
    final community = _community;
    if (community == null) return;
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.leaveCommunity),
        content: Text(l.leaveCommunityConfirm(community.displayName)),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.leave),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    await _guarded(() async {
      await widget.api.leaveCommunity(community.id);
      if (!mounted) return;
      setState(() {
        _selected = null;
        _pendingChannelId = '';
        _clearThread();
      });
    }, l.leaveCommunity);
  }

  /// _openManage opens the staff screen for the open community (GUI-23). The
  /// engine still enforces permissions; a non-staff member sees the same form
  /// but its writes fail with an authorization error.
  void _openManage() {
    final community = _community;
    if (community == null) return;
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => AdminScreen(api: widget.api, community: community),
      ),
    );
  }

  /// _openMembers opens the full-screen memberlist, which carries the per-member
  /// moderation actions (kick/ban/roles) (GUI-23).
  void _openMembers() {
    final community = _community;
    if (community == null) return;
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => MembersScreen(api: widget.api, community: community),
      ),
    );
  }

  /// _invitePeople invites people to the open community (GUI-23). An optional
  /// recipient npub sends a CORD-05 §6 Direct Invite straight to them; leaving
  /// it empty mints a shareable link instead. Full invite management (revoke,
  /// list) stays in the community settings screen.
  Future<void> _invitePeople() async {
    final community = _community;
    if (community == null) return;
    final l = AppLocalizations.of(context);
    final recipient = await _promptText(
      title: l.invitePeople,
      label: l.directInviteRecipient,
      action: l.invitePeople,
      hint: l.directInviteRecipientHint,
    );
    if (recipient == null) return; // cancelled
    try {
      if (recipient.isEmpty) {
        final invite = await widget.api.createInvite(community: community.id);
        if (!mounted) return;
        await _showShareLink(invite.link);
      } else {
        await widget.api.sendDirectInvite(
          community: community.id,
          recipient: recipient,
        );
        if (!mounted) return;
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.directInviteSent)));
      }
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.createInviteFailed('$error'))));
    }
  }

  /// _shareProfile copies the active account's npub for sharing (GUI-23). Only
  /// the public key is involved, so external (NIP-07) accounts work too.
  Future<void> _shareProfile() async {
    final l = AppLocalizations.of(context);
    try {
      final npub = await widget.api.exportNpub(widget.api.activeAccount);
      if (!mounted) return;
      await _showShareLink(
        npub,
        title: l.shareProfileTitle,
        label: l.npubLabel,
        copied: l.profileShareCopied,
      );
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.shareProfile, '$error'))),
      );
    }
  }

  /// _showShareLink shows a copyable string: an invite URL or a profile npub.
  Future<void> _showShareLink(
    String value, {
    String? title,
    String? label,
    String? copied,
  }) {
    final l = AppLocalizations.of(context);
    return showDialog<void>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(title ?? l.inviteLink),
        content: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            if (label != null) ...[
              Text(label, style: Theme.of(context).textTheme.labelMedium),
              const SizedBox(height: 4),
            ],
            SelectableText(value),
          ],
        ),
        actions: [
          TextButton(
            onPressed: () async {
              await Clipboard.setData(ClipboardData(text: value));
              if (!dialogContext.mounted) return;
              ScaffoldMessenger.of(
                dialogContext,
              ).showSnackBar(SnackBar(content: Text(copied ?? l.copied)));
            },
            child: Text(l.copy),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(),
            child: Text(l.done),
          ),
        ],
      ),
    );
  }

  /// _openAccountMenu is the rail/sidebar account affordance (GUI-23): profile
  /// actions, account switching, adding a key, NIP-07 login (web), and settings.
  /// Edit profile opens the kind-0 editor; actions the engine still does not
  /// back (status, wallet) are shown disabled so the menu mirrors the reference
  /// layout.
  Future<void> _openAccountMenu() async {
    final l = AppLocalizations.of(context);
    final accounts = widget.api.accounts;
    final active = widget.api.activeAccount;
    // The active account is already shown in the header, so the switch list
    // only offers the others; an account cannot be switched to itself.
    final others = accounts.where((account) => account != active).toList();
    await showModalBottomSheet<void>(
      context: context,
      builder: (sheetContext) => SafeArea(
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              // The active account's profile shown inline (avatar, name, nip05,
              // about, and npub), not behind a second tap.
              Padding(
                padding: const EdgeInsets.fromLTRB(24, 12, 24, 8),
                child: ProfileView(
                  api: widget.api,
                  pubkey: active,
                  profile: _accountProfile,
                ),
              ),
              const Divider(height: 1),
              ListTile(
                key: const Key('account-edit-profile'),
                leading: const Icon(Icons.edit_outlined),
                title: Text(l.editProfile),
                onTap: () {
                  // Close the menu first: the editor is a full-screen route, so
                  // going back lands on the workspace, not a stale menu.
                  Navigator.of(sheetContext).pop();
                  _editProfile(active);
                },
              ),
              _unavailableTile(l.setStatus, Icons.sentiment_satisfied_alt),
              ListTile(
                key: const Key('account-share-profile'),
                leading: const Icon(Icons.ios_share),
                title: Text(l.shareProfile),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _shareProfile();
                },
              ),
              _unavailableTile(l.wallet, Icons.account_balance_wallet_outlined),
              const Divider(height: 1),
              if (others.isNotEmpty) ...[
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 8, 16, 4),
                  child: Align(
                    alignment: Alignment.centerLeft,
                    child: Text(
                      l.switchAccount.toUpperCase(),
                      style: Theme.of(context).textTheme.labelSmall,
                    ),
                  ),
                ),
                for (final account in others)
                  ListTile(
                    key: Key('account-$account'),
                    leading: const Icon(Icons.person_outline),
                    title: Text(shortNpub(account)),
                    // A non-active account gets its own log out button on the
                    // right, so it can be signed out without switching to it
                    // first (GUI-23).
                    trailing: IconButton(
                      key: Key('account-logout-$account'),
                      icon: const Icon(Icons.logout),
                      tooltip: l.logOut,
                      onPressed: () {
                        Navigator.of(sheetContext).pop();
                        _logout(account);
                      },
                    ),
                    onTap: () {
                      Navigator.of(sheetContext).pop();
                      _switchAccount(account);
                    },
                  ),
              ],
              ListTile(
                key: const Key('account-add'),
                leading: const Icon(Icons.person_add_alt),
                title: Text(l.addAnotherAccount),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _addAccount();
                },
              ),
              if (widget.isNip07Available())
                ListTile(
                  key: const Key('account-login-nip07'),
                  leading: const Icon(Icons.extension),
                  title: Text(l.loginWithNip07),
                  onTap: () {
                    Navigator.of(sheetContext).pop();
                    _loginNip07();
                  },
                ),
              const Divider(height: 1),
              // The standalone log out row signs out the active account.
              ListTile(
                key: const Key('account-logout'),
                leading: const Icon(Icons.logout),
                title: Text(l.logOut),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _logout(active);
                },
              ),
              const Divider(height: 1),
              ListTile(
                key: const Key('account-settings'),
                leading: const Icon(Icons.settings_outlined),
                title: Text(l.settings),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _openSettings();
                },
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// _editProfile opens the kind-0 editor for [pubkey] and refreshes the account
  /// bars with the profile the engine cached. The editor pops with null when it
  /// is cancelled, so nothing changes then.
  Future<void> _editProfile(String pubkey) async {
    final updated = await Navigator.of(context).push<Profile>(
      MaterialPageRoute<Profile>(
        builder: (_) => EditProfileScreen(
          api: widget.api,
          account: pubkey,
          profile: _accountProfile,
        ),
      ),
    );
    if (updated == null || !mounted) return;
    setState(() => _accountProfile = updated);
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(content: Text(AppLocalizations.of(context).profileSaved)),
    );
  }

  /// _unavailableTile is a menu row for an action the engine does not back yet
  /// (GUI-23): disabled and labelled so the gap is explicit rather than a dead
  /// tap.
  Widget _unavailableTile(String title, IconData icon) {
    return ListTile(
      enabled: false,
      leading: Icon(icon),
      title: Text(title),
      subtitle: Text(AppLocalizations.of(context).notAvailableYet),
    );
  }

  Future<void> _switchAccount(String pubkey) async {
    if (pubkey == widget.api.activeAccount) return;
    try {
      await widget.api.selectAccount(pubkey);
      widget.onAccountChanged();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.accountSwitchFailed('$error'))));
    }
  }

  /// _logout signs [pubkey] out of this device after an explicit confirmation.
  /// The engine keeps the account's communities and local data, so logging in
  /// again with the same key restores them; only the account credential is
  /// dropped. Works for the active account (the standalone row) and for any
  /// other account (the per-row button).
  Future<void> _logout(String pubkey) async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.logOutTitle),
        content: Text(l.logOutBody),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            key: const Key('logout-confirm'),
            style: FilledButton.styleFrom(
              backgroundColor: Theme.of(dialogContext).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.logOut),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    try {
      await widget.api.logoutAccount(pubkey);
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.loggedOut)));
      widget.onAccountChanged();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.logOut, '$error'))),
      );
    }
  }

  /// _addAccount opens the same identity-entry screen as first-run onboarding
  /// (generate, import an nsec, bunker login, or NIP-07) as a route over the
  /// shell, so adding an account from the account menu behaves exactly like the
  /// original `Generate new identity` flow. The screen pops back to the shell
  /// once it succeeds; a back navigation cancels without adding an account.
  Future<void> _addAccount() async {
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (routeContext) => OnboardingScreen(
          api: widget.api,
          isNip07Available: widget.isNip07Available,
          getNip07PublicKey: widget.getNip07PublicKey,
          onAccountChanged: () {
            // Leave the add-account screen before the shell remounts under the
            // newly added (now active) account.
            if (routeContext.mounted) Navigator.of(routeContext).pop();
            widget.onAccountChanged();
          },
        ),
      ),
    );
  }

  /// _loginNip07 adds the account a NIP-07 browser extension exposes. Logging
  /// in again with the active account is cancelled: the account list does not
  /// change, so the caches cleared by onAccountChanged would never be reloaded.
  Future<void> _loginNip07() async {
    final l = AppLocalizations.of(context);
    try {
      final pubkey = await widget.getNip07PublicKey();
      if (pubkey == null) {
        if (!mounted) return;
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.nip07Unavailable)));
        return;
      }
      if (widget.api.isActiveAccount(pubkey)) {
        if (!mounted) return;
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.nip07AlreadyLoggedIn)));
        return;
      }
      await widget.api.loginNip07(pubkey);
      widget.onAccountChanged();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.nip07LoginFailed('$error'))));
    }
  }

  Future<void> _guarded(Future<void> Function() action, String label) async {
    try {
      await action();
      await _loadCommunities();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.actionFailed(label, '$error'))));
    }
  }

  Future<String?> _promptText({
    required String title,
    required String label,
    required String action,
    String? hint,
  }) {
    final controller = TextEditingController();
    return showDialog<String>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(title),
        content: TextField(
          key: const Key('prompt-input'),
          controller: controller,
          autofocus: true,
          decoration: InputDecoration(labelText: label, hintText: hint),
          onSubmitted: (value) => Navigator.of(dialogContext).pop(value),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(),
            child: Text(AppLocalizations.of(context).cancel),
          ),
          FilledButton(
            key: const Key('prompt-confirm'),
            onPressed: () =>
                Navigator.of(dialogContext).pop(controller.text.trim()),
            child: Text(action),
          ),
        ],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    if (_loading) {
      // The community list is the first relay round-trip after login; name it so
      // a fresh account's wait explains itself.
      return Scaffold(
        body: LoadingStatus(
          label: AppLocalizations.of(context).loadingCommunities,
        ),
      );
    }
    return PopScope(
      // Intercept the Android system back so it navigates in-app (close a
      // thread, or return the portrait PageView to the list) rather than
      // popping the root route and leaving the app. With no in-app target the
      // pop proceeds and the app exits normally.
      canPop: !_hasInAppBack,
      onPopInvokedWithResult: (didPop, _) {
        if (didPop) return;
        _handleSystemBack();
      },
      child: LayoutBuilder(
        builder: (context, constraints) {
          final wide = constraints.maxWidth >= AppShell.wideBreakpoint;
          _wide = wide;
          if (_showDiscover) {
            return wide
                ? _buildWideDiscover(context)
                : _buildNarrowDiscover(context);
          }
          if (_showInbox) {
            return wide ? _buildWideInbox(context) : _buildNarrowInbox(context);
          }
          // With Discover and Inbox both gated off, an account with no
          // communities has no fallback workspace to land on.
          if (_community == null) return _buildEmpty(context);
          return wide
              ? _buildWide(context, _community!)
              : _buildNarrow(context);
        },
      ),
    );
  }

  /// _buildEmpty is the landing view when there is no community to open and
  /// both fallback workspaces (Discover, Inbox) are gated off. The rail's add
  /// button is still available; these actions make the first-run path obvious.
  Widget _buildEmpty(BuildContext context) {
    final l = AppLocalizations.of(context);
    return Scaffold(
      body: Column(
        children: [
          Expanded(
            child: Row(
              children: [
                _buildRail(
                  selected: null,
                  inboxSelected: false,
                  discoverSelected: false,
                ),
                const VerticalDivider(width: 1),
                Expanded(
                  child: Center(
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Icon(
                          Icons.groups_outlined,
                          size: 56,
                          color: Theme.of(context).colorScheme.onSurfaceVariant,
                        ),
                        const SizedBox(height: 16),
                        Text(
                          l.noCommunities,
                          style: Theme.of(context).textTheme.titleLarge,
                        ),
                        const SizedBox(height: 8),
                        Text(l.noCommunitiesHint, textAlign: TextAlign.center),
                        const SizedBox(height: 20),
                        FilledButton.icon(
                          key: const Key('empty-create-community'),
                          icon: const Icon(Icons.add),
                          label: Text(l.newCommunity),
                          onPressed: _createCommunity,
                        ),
                        TextButton.icon(
                          key: const Key('empty-join-community'),
                          icon: const Icon(Icons.link),
                          label: Text(l.joinViaInvite),
                          onPressed: _joinCommunity,
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ),
          ),
          const Divider(height: 1),
          _accountBar(),
        ],
      ),
    );
  }

  Widget _buildWide(BuildContext context, Community community) {
    return Scaffold(
      body: Row(
        children: [
          SizedBox(
            // Rail (72) + divider (1) + channel sidebar (280).
            width: 353,
            child: _buildWorkspacePane(context, community, wide: true),
          ),
          const VerticalDivider(width: 1),
          Expanded(child: _buildContent(context, community)),
          if (_showMembers) ...[
            const VerticalDivider(width: 1),
            SizedBox(
              width: 240,
              child: MembersPanel(
                key: ValueKey(community.id),
                api: widget.api,
                community: community,
              ),
            ),
          ],
        ],
      ),
    );
  }

  /// _buildWorkspacePane is the community rail and the channel list sharing one
  /// column, with a single account/settings bar spanning both (GUI-33). Narrow
  /// layouts let the channel list fill the remaining width and push a channel
  /// as a screen.
  Widget _buildWorkspacePane(
    BuildContext context,
    Community community, {
    required bool wide,
  }) {
    final contents = Row(
      children: [
        _buildRail(
          selected: community,
          inboxSelected: false,
          discoverSelected: false,
        ),
        const VerticalDivider(width: 1),
        if (wide)
          SizedBox(width: 280, child: _buildSidebar(community, wide: true))
        else
          Expanded(child: _buildSidebar(community, wide: false)),
      ],
    );
    return Column(
      children: [
        Expanded(child: contents),
        const Divider(height: 1),
        _accountBar(),
      ],
    );
  }

  /// _buildRail builds the left rail shared by the community and Inbox workspaces.
  Widget _buildRail({
    required Community? selected,
    required bool inboxSelected,
    required bool discoverSelected,
  }) {
    return _CommunityRail(
      communities: _communities,
      selected: selected,
      inboxSelected: inboxSelected,
      discoverSelected: discoverSelected,
      inboxUnread: _inboxUnread,
      unreadIds: <String>{
        for (final candidate in _communities)
          if (_liveUnread[candidate.id] ?? candidate.unread) candidate.id,
      },
      mentionUnreadIds: _mentionUnreadCommunities,
      onSelect: _selectCommunity,
      onSelectInbox: _selectInbox,
      onSelectDiscover: _selectDiscover,
      onAdd: _openAddCommunity,
      onReorder: _onReorderCommunities,
    );
  }

  /// _buildWideInbox is the wide Inbox layout: the rail and an Inbox list
  /// column beside the Inbox content. It replaces the old empty-state screen when
  /// the account has no communities (GUI-77).
  Widget _buildWideInbox(BuildContext context) {
    return Scaffold(
      body: Row(
        children: [
          SizedBox(width: 353, child: _buildInboxWorkspacePane(wide: true)),
          const VerticalDivider(width: 1),
          Expanded(
            child: InboxScreen(
              api: widget.api,
              peer: _selectedDmPeer,
              profile: _selectedDmPeer == null
                  ? null
                  : _dmProfiles[_selectedDmPeer],
              blocked: _selectedDmConversation?.blocked ?? false,
              system: _inboxSystem,
              invite: _selectedInvite,
              inviteProfile: _inviteProfile(_selectedInvite),
              onJoinInvite: _joinInviteFromInbox,
              mentions: _inboxMentionsSelected,
              mentionList: _inboxMentions,
              profiles: _dmProfiles,
              onOpenMention: _openMention,
              reloadToken: 0,
              onChanged: _loadDmConversations,
            ),
          ),
        ],
      ),
    );
  }

  /// _buildInboxWorkspacePane is the rail and Inbox list sharing one column, matching
  /// the community workspace's rail + sidebar layout.
  Widget _buildInboxWorkspacePane({required bool wide}) {
    final list = InboxList(
      conversations: _dmConversations,
      profiles: _dmProfiles,
      selectedPeer: _selectedDmPeer,
      onSelect: _selectDmPeer,
      onToggleMute: _toggleDmMute,
      onToggleBlock: _toggleDmBlock,
      onSelectSystem: _selectInboxSystem,
      systemSelected: _inboxSystem,
      systemUnread: _systemUnread,
      onSelectMentions: _selectInboxMentions,
      mentionsSelected: _inboxMentionsSelected,
      mentionsUnread: _mentionsUnread,
      invites: _inboxInvites,
      selectedInviteId: _selectedInviteId,
      onSelectInvite: _selectInvite,
      loading: _dmLoading,
    );
    final contents = Row(
      children: [
        _buildRail(
          selected: null,
          inboxSelected: true,
          discoverSelected: false,
        ),
        const VerticalDivider(width: 1),
        if (wide) SizedBox(width: 280, child: list) else Expanded(child: list),
      ],
    );
    return Column(
      children: [
        Expanded(child: contents),
        const Divider(height: 1),
        _accountBar(),
      ],
    );
  }

  /// _buildNarrowInbox is the portrait Inbox layout: the rail and Inbox list
  /// on the first page, the Inbox content on the second.
  Widget _buildNarrowInbox(BuildContext context) {
    return Scaffold(
      body: SafeArea(
        child: PageView(
          controller: _narrowPages,
          allowImplicitScrolling: true,
          onPageChanged: _onNarrowPageChanged,
          physics: const SnappyPageScrollPhysics(),
          children: [
            _buildInboxWorkspacePane(wide: false),
            _buildNarrowInboxContent(context),
          ],
        ),
      ),
    );
  }

  /// _buildNarrowInboxContent is the Inbox page of the portrait PageView: a header
  /// with a back affordance to the rail and Inbox list, then the Inbox screen.
  Widget _buildNarrowInboxContent(BuildContext context) {
    // An open conversation or the system row gets InboxScreen's own header;
    // otherwise show the Inbox header over the empty state.
    if (_inboxSystem) {
      return InboxScreen(
        api: widget.api,
        system: true,
        onBack: _showNarrowList,
      );
    }
    final invite = _selectedInvite;
    if (invite != null) {
      return InboxScreen(
        api: widget.api,
        invite: invite,
        inviteProfile: _inviteProfile(invite),
        onJoinInvite: _joinInviteFromInbox,
        onBack: _showNarrowList,
      );
    }
    if (_inboxMentionsSelected) {
      return InboxScreen(
        api: widget.api,
        mentions: true,
        mentionList: _inboxMentions,
        profiles: _dmProfiles,
        onOpenMention: _openMention,
        onBack: _showNarrowList,
      );
    }
    if (_selectedDmPeer != null) {
      return InboxScreen(
        api: widget.api,
        peer: _selectedDmPeer,
        profile: _dmProfiles[_selectedDmPeer],
        blocked: _selectedDmConversation?.blocked ?? false,
        reloadToken: 0,
        onChanged: _loadDmConversations,
        onBack: _showNarrowList,
      );
    }
    final l = AppLocalizations.of(context);
    return Column(
      children: [
        SizedBox(
          height: 52,
          child: Row(
            children: [
              BackButton(onPressed: _showNarrowList),
              const SizedBox(width: 4),
              Expanded(
                child: Text(
                  l.inbox,
                  style: Theme.of(context).textTheme.titleMedium,
                  overflow: TextOverflow.ellipsis,
                ),
              ),
            ],
          ),
        ),
        const Divider(height: 1),
        Expanded(child: InboxScreen(api: widget.api, peer: null)),
      ],
    );
  }

  Widget _buildSidebar(Community community, {required bool wide}) {
    return ChannelSidebar(
      key: ValueKey(community.id),
      api: widget.api,
      community: community,
      // Both layouts report the open channel so its row gets the active bar and
      // its unread clears; narrow pages to the chat on tap but keeps the list
      // mounted (GUI-37, GUI-72).
      selectedChannelId: _selected?.id,
      onSelect: wide ? _selectChannel : _openChannel,
      onOpenThread: _openThreadFromList,
      selectedThreadRoot: _threadRoot?.id,
      onJoinVoice: _openCallFor,
      onChannelsLoaded: _onChannelsLoaded,
      mentionUnreadIds: _mentionUnreadChannels,
      onUnreadChanged: (unread) => _setCommunityUnread(community.id, unread),
      onManage: _openManage,
      onInvite: _invitePeople,
      onMembers: _openMembers,
      onLeave: _leaveCommunity,
    );
  }

  /// _buildWideDiscover is the wide Discover layout: the rail and section list
  /// beside the section's content, mirroring the community workspace.
  Widget _buildWideDiscover(BuildContext context) {
    return Scaffold(
      body: Row(
        children: [
          SizedBox(width: 353, child: _buildDiscoverWorkspacePane(wide: true)),
          const VerticalDivider(width: 1),
          Expanded(child: _discoverContent(context)),
        ],
      ),
    );
  }

  /// _buildDiscoverWorkspacePane is the rail and the Discover section list
  /// sharing one column, with the account bar spanning both.
  Widget _buildDiscoverWorkspacePane({required bool wide}) {
    final list = DiscoverSectionList(
      selected: _discoverSection,
      onSelect: _selectDiscoverSection,
    );
    final contents = Row(
      children: [
        _buildRail(
          selected: null,
          inboxSelected: false,
          discoverSelected: true,
        ),
        const VerticalDivider(width: 1),
        if (wide) SizedBox(width: 280, child: list) else Expanded(child: list),
      ],
    );
    return Column(
      children: [
        Expanded(child: contents),
        const Divider(height: 1),
        _accountBar(),
      ],
    );
  }

  /// _discoverContent is the Discover content pane for the open section.
  Widget _discoverContent(BuildContext context) {
    return DiscoverScreen(
      key: ValueKey('discover-${_discoverSection.name}'),
      api: widget.api,
      section: _discoverSection,
      onJoin: _joinDiscovered,
      onOpen: _openCommunity,
    );
  }

  /// _buildNarrowDiscover is the portrait Discover layout: the rail and section
  /// list on the first page, the section's content on the second.
  Widget _buildNarrowDiscover(BuildContext context) {
    return Scaffold(
      body: SafeArea(
        child: PageView(
          controller: _narrowPages,
          allowImplicitScrolling: true,
          onPageChanged: _onNarrowPageChanged,
          physics: const SnappyPageScrollPhysics(),
          children: [
            _buildDiscoverWorkspacePane(wide: false),
            DiscoverScreen(
              key: ValueKey('discover-${_discoverSection.name}'),
              api: widget.api,
              section: _discoverSection,
              onJoin: _joinDiscovered,
              onOpen: _openCommunity,
              onBack: _showNarrowList,
            ),
          ],
        ),
      ),
    );
  }

  /// _joinDiscovered joins a confirmed Discover listing and switches to the
  /// joined community. The confirmation dialog lives in the Discover screen;
  /// this runs the actual join and the rail reload.
  Future<void> _joinDiscovered(DiscoveredCommunity community) async {
    final l = AppLocalizations.of(context);
    await _guarded(() async {
      final joined = await widget.api.joinLink(community.link);
      _afterJoin(joined);
    }, l.joinCommunity);
  }

  /// _setCommunityUnread records the open community's live unread flag for the
  /// rail (GUI-54). The report can arrive during a rebuild (the sidebar clears a
  /// channel's unread in didUpdateWidget), so the state write is deferred to
  /// after the frame.
  void _setCommunityUnread(String community, bool unread) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || _liveUnread[community] == unread) return;
      setState(() => _liveUnread[community] = unread);
    });
  }

  /// _buildNarrow pages the channel list (left) and the chat (right) in portrait
  /// layouts (GUI-37). The chat for the restored last view is loaded up front
  /// (`allowImplicitScrolling` pre-builds the adjacent page); tapping a channel
  /// animates to the chat page and swiping moves both ways.
  Widget _buildNarrow(BuildContext context) {
    return Scaffold(
      body: SafeArea(
        child: PageView(
          controller: _narrowPages,
          allowImplicitScrolling: true,
          onPageChanged: _onNarrowPageChanged,
          // While a thread is open the horizontal drag belongs to the thread's
          // swipe-to-close, not to paging (a right swipe must return to the
          // chat, not jump over it to the channel list). With no thread the
          // PageView keeps the finger-following list <-> chat swipe, with a
          // firmer settle so it sticks to a page.
          physics: _threadRoot != null
              ? const NeverScrollableScrollPhysics()
              : const SnappyPageScrollPhysics(),
          children: [
            _buildWorkspacePane(context, _community!, wide: false),
            _buildNarrowContent(context, _community!),
          ],
        ),
      ),
    );
  }

  /// _buildNarrowContent is the chat page of the portrait PageView: a header
  /// with a back affordance to the channel list, the inline call area, and the
  /// timeline. Its icon order mirrors the wide content header (GUI-39).
  Widget _buildNarrowContent(BuildContext context, Community community) {
    final l = AppLocalizations.of(context);
    final channel = _selected;
    final inCall = _inCallFor(community, channel);
    return Column(
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 4),
            child: Row(
              children: [
                // A thread open in the content pane gets a back that returns to
                // the channel chat; otherwise back returns to the channel list.
                BackButton(
                  key: const Key('narrow-back'),
                  onPressed: _threadRoot != null
                      ? _closeThread
                      : _showChannelList,
                ),
                const SizedBox(width: 4),
                if (_threadRoot != null) ...[
                  const Icon(Icons.forum_outlined, size: 18),
                  const SizedBox(width: 8),
                ],
                Expanded(
                  child: Text(
                    _threadRoot != null
                        ? _threadTitle(l, _threadRoot!)
                        : channel?.displayName ?? l.selectChannel,
                    maxLines: 1,
                    style: Theme.of(context).textTheme.titleMedium,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                if (channel != null &&
                    (inCall || channel.canInChannel(PermBits.connect)))
                  IconButton(
                    key: const Key('call-toggle'),
                    // A hanging-up affordance reads as an end action, so it
                    // takes the error colour instead of the neutral icon.
                    icon: Icon(
                      inCall ? Icons.call_end : Icons.call,
                      color: inCall
                          ? Theme.of(context).colorScheme.error
                          : null,
                    ),
                    tooltip: inCall ? l.leaveCall : l.call,
                    onPressed: inCall ? () => _leaveCall() : _openCall,
                  ),
                IconButton(
                  key: const Key('narrow-members'),
                  icon: const Icon(Icons.people_outline),
                  tooltip: l.members,
                  onPressed: _openMembers,
                ),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        if (inCall)
          _buildCallPanel(community, maximized: _callMaximized)
        else if (channel != null)
          // Someone else's call in this channel: name them and offer to join.
          CallBanner(
            key: ValueKey('call-banner-${community.id}/${channel.id}'),
            api: widget.api,
            community: community,
            channel: channel,
            onJoin: () => _openCallFor(channel),
          ),
        if (!(inCall && _callMaximized))
          Expanded(
            child: channel == null
                ? LoadingStatus(
                    label: AppLocalizations.of(context).loadingChannels,
                  )
                : Stack(
                    children: [
                      // The chat stays mounted under an open thread, so closing
                      // the thread reveals it instantly (and keeps its scroll).
                      Positioned.fill(
                        child: TimelineView(
                          key: ValueKey('${community.id}/${channel.id}'),
                          api: widget.api,
                          community: community,
                          channel: channel,
                          anchorId: _pendingAnchorId,
                          anchorAt: _pendingAnchorAt,
                          onJoinInvite: _joinInviteFromCard,
                          isMember: (id) =>
                              _communities.any((entry) => entry.id == id),
                          onOpenCommunity: _openCommunity,
                          onOpenThread: _openThread,
                        ),
                      ),
                      if (_threadRoot != null)
                        // A right swipe on the thread follows the finger and
                        // closes it back to the chat (the iOS back gesture),
                        // instead of the PageView paging past the chat to the
                        // channel list. The thread paints an opaque page so the
                        // mounted chat behind it does not show through; the
                        // transparent Dismissible background reveals the chat only
                        // as the thread slides away.
                        Positioned.fill(
                          child: Dismissible(
                            key: ValueKey(
                              'thread-swipe-${community.id}/${channel.id}/'
                              '${_threadRoot!.id}',
                            ),
                            direction: DismissDirection.startToEnd,
                            resizeDuration: null,
                            onDismissed: (_) => _closeThread(),
                            background: const SizedBox.expand(),
                            child: ColoredBox(
                              color: Theme.of(context).scaffoldBackgroundColor,
                              child: ThreadView(
                                key: ValueKey(
                                  'thread-${community.id}/${channel.id}/'
                                  '${_threadRoot!.id}',
                                ),
                                api: widget.api,
                                community: community,
                                channel: channel,
                                root: _threadRoot!,
                                isMember: (id) =>
                                    _communities.any((entry) => entry.id == id),
                              ),
                            ),
                          ),
                        ),
                    ],
                  ),
          ),
      ],
    );
  }

  /// _showChannelList returns the portrait PageView to the channel list.
  void _showChannelList() {
    if (!_narrowPages.hasClients) return;
    _narrowPages.animateToPage(
      0,
      duration: const Duration(milliseconds: 250),
      curve: Curves.easeOut,
    );
  }

  /// _hasInAppBack reports whether an Android system back should be handled
  /// inside the app instead of popping the root route (which leaves the app): a
  /// thread open in the content pane, or the portrait layout showing a content
  /// page (chat / Inbox) rather than the list.
  bool get _hasInAppBack {
    if (_threadRoot != null) return true;
    if (_wide) return false;
    return _narrowPage > 0;
  }

  /// _handleSystemBack mirrors the content header's back button: close an open
  /// thread, otherwise return the portrait PageView to the list.
  void _handleSystemBack() {
    if (_threadRoot != null) {
      _closeThread();
      return;
    }
    if (!_wide && _narrowPage > 0) _showChannelList();
  }

  /// _onNarrowPageChanged records the portrait PageView's page so the Android
  /// system back knows whether it has an in-app target.
  void _onNarrowPageChanged(int page) {
    if (mounted && page != _narrowPage) setState(() => _narrowPage = page);
  }

  /// _openChannel selects [channel] and pages the portrait layout to the chat.
  void _openChannel(Channel channel) {
    if (_selected?.id != channel.id) {
      setState(() {
        _selected = channel;
        _pendingAnchorId = '';
        _pendingAnchorAt = 0;
        _callMaximized = false;
        _clearThread();
      });
      final community = _community;
      if (community != null) {
        _communityRepo.putLastChannel(community.id, channel.id);
      }
      _persistLastView();
    }
    _syncNarrowPage();
  }

  /// _syncNarrowPage moves the portrait PageView to the chat page (1) when the
  /// selected channel changes from the channel list.
  void _syncNarrowPage() {
    if (!_narrowPages.hasClients) return;
    _narrowPages.animateToPage(
      1,
      duration: const Duration(milliseconds: 250),
      curve: Curves.easeOut,
    );
  }

  /// _openAddCommunity offers the community create / join entry points from the
  /// rail.
  Future<void> _openAddCommunity() async {
    final l = AppLocalizations.of(context);
    await showModalBottomSheet<void>(
      context: context,
      builder: (sheetContext) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            ListTile(
              key: const Key('rail-add-create'),
              leading: const Icon(Icons.add),
              title: Text(l.newCommunity),
              onTap: () {
                Navigator.of(sheetContext).pop();
                _createCommunity();
              },
            ),
            ListTile(
              key: const Key('rail-add-join'),
              leading: const Icon(Icons.link),
              title: Text(l.joinViaInvite),
              onTap: () {
                Navigator.of(sheetContext).pop();
                _joinCommunity();
              },
            ),
          ],
        ),
      ),
    );
  }

  /// _accountBar is the single account/settings bar spanning the community rail
  /// and the channel list (GUI-33): the account affordance and settings, with
  /// the active-call status above them so a call made anywhere stays visible
  /// wherever the user navigates.
  Widget _accountBar() {
    final l = AppLocalizations.of(context);
    final account = widget.api.activeAccount;
    final label = authorLabel(account, _accountProfile);
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 4),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          _callStatusBar(),
          Row(
            children: [
              Expanded(
                child: TextButton(
                  key: const Key('account-bar'),
                  onPressed: _openAccountMenu,
                  child: Row(
                    children: [
                      UserAvatar(
                        pubkey: account,
                        profile: _accountProfile,
                        radius: 12,
                      ),
                      const SizedBox(width: 8),
                      Expanded(
                        child: Text(
                          label.name,
                          overflow: TextOverflow.ellipsis,
                          textAlign: TextAlign.start,
                        ),
                      ),
                    ],
                  ),
                ),
              ),
              IconButton(
                key: const Key('settings-bar'),
                icon: const Icon(Icons.settings_outlined, size: 20),
                tooltip: l.settings,
                onPressed: _openSettings,
              ),
            ],
          ),
        ],
      ),
    );
  }

  /// _callStatusBar is the bottom-left call indicator: the active channel and a
  /// hang-up button. Tapping it returns to the call's channel; the end button
  /// leaves the call. It renders nothing when no call is active.
  Widget _callStatusBar() {
    final session = _call;
    if (session == null) return const SizedBox.shrink();
    final l = AppLocalizations.of(context);
    final scheme = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.only(bottom: 4),
      child: ListenableBuilder(
        listenable: session,
        builder: (context, _) => Material(
          color: scheme.secondaryContainer,
          borderRadius: BorderRadius.circular(8),
          child: InkWell(
            key: const Key('call-status'),
            onTap: _goToCall,
            borderRadius: BorderRadius.circular(8),
            child: Padding(
              padding: const EdgeInsets.only(left: 8),
              child: Row(
                children: [
                  Icon(
                    Icons.call,
                    size: 16,
                    color: scheme.onSecondaryContainer,
                  ),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      l.inCallWithChannel(session.channel.displayName),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(color: scheme.onSecondaryContainer),
                    ),
                  ),
                  if (session.connecting || session.busy)
                    const Padding(
                      padding: EdgeInsets.symmetric(horizontal: 4),
                      child: SizedBox(
                        height: 16,
                        width: 16,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      ),
                    ),
                  IconButton(
                    key: const Key('call-hangup'),
                    icon: const Icon(Icons.call_end, size: 18),
                    color: scheme.error,
                    tooltip: l.leaveCall,
                    visualDensity: VisualDensity.compact,
                    onPressed: () => _leaveCall(),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }

  Widget _buildContent(BuildContext context, Community community) {
    final l = AppLocalizations.of(context);
    final channel = _selected;
    final inCall = _inCallFor(community, channel);
    return Column(
      children: [
        _buildContentHeader(context, l, community, channel),
        // const Divider(height: 1),
        if (inCall)
          _buildCallPanel(community, maximized: _callMaximized)
        else if (channel != null)
          CallBanner(
            key: ValueKey('call-banner-${community.id}/${channel.id}'),
            api: widget.api,
            community: community,
            channel: channel,
            onJoin: () => _openCallFor(channel),
          ),
        if (!(inCall && _callMaximized))
          Expanded(
            child: channel == null
                ? LoadingStatus(label: l.loadingChannels)
                : _threadRoot != null
                ? ThreadView(
                    key: ValueKey(
                      'thread-${community.id}/${channel.id}/${_threadRoot!.id}',
                    ),
                    api: widget.api,
                    community: community,
                    channel: channel,
                    root: _threadRoot!,
                    isMember: (id) =>
                        _communities.any((entry) => entry.id == id),
                  )
                : TimelineView(
                    key: ValueKey('${community.id}/${channel.id}'),
                    api: widget.api,
                    community: community,
                    channel: channel,
                    anchorId: _pendingAnchorId,
                    anchorAt: _pendingAnchorAt,
                    onJoinInvite: _joinInviteFromCard,
                    isMember: (id) =>
                        _communities.any((entry) => entry.id == id),
                    onOpenCommunity: _openCommunity,
                    onOpenThread: _openThread,
                  ),
          ),
      ],
    );
  }

  Widget _buildContentHeader(
    BuildContext context,
    AppLocalizations l,
    Community community,
    Channel? channel,
  ) {
    final inCall = _inCallFor(community, channel);
    return SizedBox(
      height: 52,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 12),
        child: Row(
          children: [
            if (_threadRoot != null)
              IconButton(
                key: const Key('thread-close'),
                icon: const Icon(Icons.arrow_back),
                tooltip: l.closeThread,
                onPressed: _closeThread,
              ),
            if (_threadRoot == null && channel != null)
              Icon(channel.private ? Icons.lock : Icons.tag, size: 18)
            else if (_threadRoot != null)
              const Icon(Icons.forum_outlined, size: 18),
            const SizedBox(width: 8),
            Expanded(
              child: Text(
                _threadRoot != null
                    ? _threadTitle(l, _threadRoot!)
                    : channel?.displayName ?? (l.selectChannel),
                maxLines: 1,
                style: Theme.of(context).textTheme.titleMedium,
                overflow: TextOverflow.ellipsis,
              ),
            ),
            if (channel != null &&
                (inCall || channel.canInChannel(PermBits.connect)))
              IconButton(
                key: const Key('call-toggle'),
                // A hanging-up affordance reads as an end action, so it takes
                // the error colour instead of the neutral icon.
                icon: Icon(
                  inCall ? Icons.call_end : Icons.call,
                  color: inCall ? Theme.of(context).colorScheme.error : null,
                ),
                tooltip: inCall ? l.leaveCall : l.call,
                onPressed: inCall ? () => _leaveCall() : _openCall,
              ),
            if (_wide)
              IconButton(
                icon: Icon(_showMembers ? Icons.people : Icons.people_outline),
                tooltip: l.members,
                onPressed: () => setState(() => _showMembers = !_showMembers),
              ),
          ],
        ),
      ),
    );
  }
}

/// _CommunityRail is the narrowest column: the community icons and the add
/// entry point. Tapping a community switches the shell's workspace. The
/// account/settings bar lives in the workspace pane below the rail and channel
/// list (GUI-33), not inside this column.
class _CommunityRail extends StatelessWidget {
  const _CommunityRail({
    required this.communities,
    required this.selected,
    required this.inboxSelected,
    required this.discoverSelected,
    required this.inboxUnread,
    required this.unreadIds,
    required this.mentionUnreadIds,
    required this.onSelect,
    required this.onSelectInbox,
    required this.onSelectDiscover,
    required this.onAdd,
    required this.onReorder,
  });

  final List<Community> communities;

  /// The open community, or null when the Inbox or Discover view is active.
  final Community? selected;

  /// Whether the Inbox entry is the active workspace.
  final bool inboxSelected;

  /// Whether the Discover entry is the active workspace.
  final bool discoverSelected;

  /// Whether the Inbox has any unread conversation (the rail dot).
  final bool inboxUnread;

  /// Ids of communities with unread channels, from the store-derived snapshot
  /// (listCommunities) merged with the open community's live sidebar report
  /// (GUI-54).
  final Set<String> unreadIds;

  /// Ids of communities with an unread mention, for the red notification badge
  /// on the community icon (GUI-95).
  final Set<String> mentionUnreadIds;
  final ValueChanged<Community> onSelect;
  final VoidCallback onSelectInbox;
  final VoidCallback onSelectDiscover;
  final VoidCallback onAdd;
  final void Function(int oldIndex, int newIndex) onReorder;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return SizedBox(
      width: 72,
      child: Column(
        children: [
          const SizedBox(height: 8),
          // Inbox sits at the top of the rail, above the communities (GUI-77).
          // Hidden with the DM feature; kept for restoration via the flag.
          if (inboxFeatureEnabled) ...[
            _buildInboxTile(context, l),
            const SizedBox(height: 4),
          ],
          Expanded(
            // Long-press-drag reorders the rail (staff-free: it is the
            // account's own self-encrypted Community List, CORD-02 §8).
            child: ReorderableListView(
              buildDefaultDragHandles: false,
              padding: EdgeInsets.zero,
              footer: Padding(
                padding: const EdgeInsets.symmetric(vertical: 4),
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    IconButton(
                      key: const Key('rail-add-community'),
                      icon: const Icon(Icons.add),
                      tooltip: l.newCommunity,
                      onPressed: onAdd,
                    ),
                    // Discover sits below New Community, at the bottom of the
                    // rail's community list. Hidden via the feature flag.
                    if (discoverFeatureEnabled) _buildDiscoverTile(context, l),
                  ],
                ),
              ),
              onReorderItem: onReorder,
              children: [
                for (var index = 0; index < communities.length; index++)
                  ReorderableDelayedDragStartListener(
                    key: ValueKey('rail-reorder-${communities[index].id}'),
                    index: index,
                    child: Padding(
                      padding: const EdgeInsets.symmetric(vertical: 4),
                      child: Tooltip(
                        message: communities[index].displayName,
                        // Manual: long-press is claimed by the rail's drag
                        // listener, so the tooltip must not compete for it
                        // (it still shows on desktop hover).
                        triggerMode: TooltipTriggerMode.manual,
                        child: InkWell(
                          key: Key('rail-${communities[index].id}'),
                          borderRadius: BorderRadius.circular(16),
                          onTap: () => onSelect(communities[index]),
                          // The Stack centers the 48x48 tile in the 72px rail
                          // and pins the left-edge indicator (GUI-54).
                          // HoverBuilder grows the unread dot on Web/desktop
                          // (GUI-31 gate).
                          child: HoverBuilder(
                            builder: (context, hovering) => SizedBox(
                              width: 72,
                              height: 48,
                              child: Stack(
                                alignment: Alignment.center,
                                children: [
                                  SizedBox(
                                    width: 48,
                                    height: 48,
                                    child: BadgedIcon(
                                      showBadge: mentionUnreadIds.contains(
                                        communities[index].id,
                                      ),
                                      badgeKey: Key(
                                        'rail-mention-${communities[index].id}',
                                      ),
                                      child: CommunityIcon(
                                        community: communities[index],
                                        size: 48,
                                      ),
                                    ),
                                  ),
                                  Positioned(
                                    left: 0,
                                    top: 0,
                                    bottom: 0,
                                    child: UnreadIndicator(
                                      id: communities[index].id,
                                      prefix: 'rail',
                                      selected:
                                          communities[index].id == selected?.id,
                                      unread: unreadIds.contains(
                                        communities[index].id,
                                      ),
                                      hovered: hovering,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ),
                        ),
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  /// _buildInboxTile is the rail's Inbox entry: a 48x48 rounded tile
  /// with the Inbox icon and the same left-edge active indicator as a community.
  Widget _buildInboxTile(BuildContext context, AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 4),
      child: Tooltip(
        message: l.inbox,
        child: InkWell(
          key: const Key('rail-inbox'),
          borderRadius: BorderRadius.circular(16),
          onTap: onSelectInbox,
          child: HoverBuilder(
            builder: (context, hovering) => SizedBox(
              width: 72,
              height: 48,
              child: Stack(
                alignment: Alignment.center,
                children: [
                  Container(
                    width: 48,
                    height: 48,
                    decoration: BoxDecoration(
                      color: inboxSelected
                          ? Theme.of(context).colorScheme.primary
                          : Theme.of(
                              context,
                            ).colorScheme.surfaceContainerHighest,
                      borderRadius: BorderRadius.circular(16),
                    ),
                    child: Icon(
                      Icons.inbox_outlined,
                      color: inboxSelected
                          ? Theme.of(context).colorScheme.onPrimary
                          : Theme.of(context).colorScheme.onSurfaceVariant,
                    ),
                  ),
                  Positioned(
                    left: 0,
                    top: 0,
                    bottom: 0,
                    child: UnreadIndicator(
                      id: 'inbox',
                      prefix: 'rail-inbox',
                      selected: inboxSelected,
                      unread: inboxUnread,
                      hovered: hovering,
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }

  /// _buildDiscoverTile is the rail's Discover entry: a 48x48 rounded tile with
  /// the compass icon and the same left-edge active indicator as the Inbox.
  Widget _buildDiscoverTile(BuildContext context, AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 4),
      child: Tooltip(
        message: l.discover,
        child: InkWell(
          key: const Key('rail-discover'),
          borderRadius: BorderRadius.circular(16),
          onTap: onSelectDiscover,
          child: HoverBuilder(
            builder: (context, hovering) => SizedBox(
              width: 72,
              height: 48,
              child: Stack(
                alignment: Alignment.center,
                children: [
                  Container(
                    width: 48,
                    height: 48,
                    decoration: BoxDecoration(
                      color: discoverSelected
                          ? Theme.of(context).colorScheme.primary
                          : Theme.of(
                              context,
                            ).colorScheme.surfaceContainerHighest,
                      borderRadius: BorderRadius.circular(16),
                    ),
                    child: Icon(
                      Icons.explore_outlined,
                      color: discoverSelected
                          ? Theme.of(context).colorScheme.onPrimary
                          : Theme.of(context).colorScheme.onSurfaceVariant,
                    ),
                  ),
                  Positioned(
                    left: 0,
                    top: 0,
                    bottom: 0,
                    child: UnreadIndicator(
                      id: 'discover',
                      prefix: 'rail-discover',
                      selected: discoverSelected,
                      unread: false,
                      hovered: hovering,
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// _NewCommunityResult is the create-community dialog's outcome: the community
/// name and its relay set (empty means the configured default).
class _NewCommunityResult {
  const _NewCommunityResult({required this.name, required this.relays});

  final String name;
  final List<String> relays;
}

/// _CreateCommunityDialog collects a community name and its relay set. "Use
/// Outbox" appends the configured Outbox relays, and the relay text is
/// validated before the dialog closes, so a typo cannot reach the publish path.
class _CreateCommunityDialog extends StatefulWidget {
  const _CreateCommunityDialog({required this.outboxRelays});

  final List<String> outboxRelays;

  @override
  State<_CreateCommunityDialog> createState() => _CreateCommunityDialogState();
}

class _CreateCommunityDialogState extends State<_CreateCommunityDialog> {
  final TextEditingController _name = TextEditingController();
  final TextEditingController _relays = TextEditingController();
  String? _error;

  @override
  void dispose() {
    _name.dispose();
    _relays.dispose();
    super.dispose();
  }

  /// _parseRelays splits the textarea on whitespace or commas and drops blanks.
  List<String> _parseRelays() => _relays.text
      .split(RegExp(r'[\s,]+'))
      .map((relay) => relay.trim())
      .where((relay) => relay.isNotEmpty)
      .toList();

  /// _invalidRelay returns the first token that is not a ws/wss URL with a
  /// host, or null when every token is valid.
  String? _invalidRelay(List<String> relays) {
    for (final relay in relays) {
      final uri = Uri.tryParse(relay);
      final scheme = uri?.scheme;
      if (uri == null ||
          (scheme != 'ws' && scheme != 'wss') ||
          uri.host.isEmpty) {
        return relay;
      }
    }
    return null;
  }

  void _useOutbox() {
    final merged = _parseRelays();
    for (final relay in widget.outboxRelays) {
      if (!merged.contains(relay)) merged.add(relay);
    }
    _relays.text = merged.join('\n');
  }

  void _submit() {
    final l = AppLocalizations.of(context);
    final name = _name.text.trim();
    if (name.isEmpty) {
      setState(() => _error = l.nameRequired);
      return;
    }
    final relays = _parseRelays();
    final invalid = _invalidRelay(relays);
    if (invalid != null) {
      setState(() => _error = l.invalidRelay(invalid));
      return;
    }
    Navigator.of(context).pop(_NewCommunityResult(name: name, relays: relays));
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return AlertDialog(
      title: Text(l.newCommunity),
      // The content can be taller than the space left by the on-screen
      // keyboard on small phones. Without a Scrollable it overflows into the
      // actions row, where Cancel paints over Use Outbox and swallows taps.
      content: SingleChildScrollView(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            TextField(
              key: const Key('prompt-input'),
              controller: _name,
              autofocus: true,
              decoration: InputDecoration(labelText: l.name),
            ),
            const SizedBox(height: 16),
            Text(
              l.relaysOnePerLine,
              style: Theme.of(context).textTheme.bodySmall,
            ),
            const SizedBox(height: 8),
            TextField(
              key: const Key('new-community-relays'),
              controller: _relays,
              maxLines: 4,
              decoration: const InputDecoration(
                hintText: 'wss://relay.example',
              ),
            ),
            const SizedBox(height: 8),
            Align(
              alignment: Alignment.centerLeft,
              child: OutlinedButton.icon(
                key: const Key('new-community-use-outbox'),
                onPressed: _useOutbox,
                icon: const Icon(Icons.outbox_outlined, size: 18),
                label: Text(l.useOutbox),
              ),
            ),
            if (_error != null) ...[
              const SizedBox(height: 8),
              Text(
                _error!,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            ],
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          key: const Key('prompt-confirm'),
          onPressed: _submit,
          child: Text(l.create),
        ),
      ],
    );
  }
}

class NoAnimationMaterialPageRoute<T> extends MaterialPageRoute<T> {
  NoAnimationMaterialPageRoute({
    required super.builder,
    super.settings,
    super.maintainState,
    super.fullscreenDialog,
  });

  @override
  Widget buildTransitions(
    BuildContext context,
    Animation<double> animation,
    Animation<double> secondaryAnimation,
    Widget child,
  ) {
    // Returning the child directly removes all transition animations
    return child;
  }
}
