import 'dart:async';
import 'dart:convert';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:image_picker/image_picker.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/scroll_memory.dart';
import 'package:concord/data/timeline_repository.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/blossom_media.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/member_sheet.dart';
import 'package:concord/features/emoji_picker.dart';
import 'package:concord/features/mention_field.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/quote_block.dart';
import 'package:concord/features/reaction_bar.dart';
import 'package:concord/features/role_colors.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/pb/event.pb.dart';

/// TimelineView is one channel's message pane: history, live appends, and the
/// input bar. It has no [Scaffold]/[AppBar], so a host (a standalone screen or
/// the app shell's content pane) can place it wherever it wants.
///
/// Switching channels is done by remounting the widget with a new [key]
/// (e.g. `ValueKey(channel.id)`); its per-channel state resets cleanly.
class TimelineView extends StatefulWidget {
  const TimelineView({
    super.key,
    required this.api,
    required this.community,
    required this.channel,
    this.onJoinInvite,
    this.isMember,
    this.onOpenCommunity,
    this.onOpenThread,
    this.anchorId = '',
    this.anchorAt = 0,
  });

  final ConcordApi api;
  final Community community;
  final Channel channel;

  /// anchorId/anchorAt open the timeline at a specific message (the mention
  /// jump): the anchor is loaded first and highlighted. Empty means the newest
  /// page.
  final String anchorId;
  final int anchorAt;

  /// Joins a community from an invite card. Defaults to a plain join; the app
  /// shell passes a handler that also switches to the joined community
  /// (GUI-58).
  final Future<void> Function(String link)? onJoinInvite;

  /// Reports whether a community is already joined, so an invite card shows
  /// Open instead of Join.
  final bool Function(String community)? isMember;

  /// Opens an already-joined community referenced by an invite card.
  final Future<void> Function(String community)? onOpenCommunity;

  /// Opens a message's thread in the content pane (THREADS_TODO §3.1). When
  /// null (a standalone screen), tapping a message falls back to the actions
  /// sheet so the legacy surface keeps working.
  final ValueChanged<Message>? onOpenThread;

  @override
  State<TimelineView> createState() => TimelineViewState();
}

class TimelineViewState extends State<TimelineView> {
  final MentionController _input = MentionController();
  final ScrollController _scroll = ScrollController();
  final FocusNode _inputFocus = FocusNode();
  // _rowKeys anchors each rendered message row so a quote tap can scroll it
  // into view (a GlobalKey per rumor id, reused across rebuilds).
  final Map<String, GlobalKey> _rowKeys = <String, GlobalKey>{};

  // The read model (messages, thread rows, reactions, profiles, roles, pins)
  // lives in TimelineRepository. These getters expose it to the build methods,
  // which no longer hold their own copy.
  TimelineRepository get _repo => ConcordData.of(widget.api).timelines;
  TimelineData? get _data =>
      _repo.state(widget.community.id, widget.channel.id);
  List<Message> get _messages => _data?.messages ?? const <Message>[];
  List<ThreadReply> get _threadReplies =>
      _data?.threadReplies ?? const <ThreadReply>[];
  Map<String, int> get _threadCounts =>
      _data?.threadCounts ?? const <String, int>{};
  Map<String, List<Reaction>> get _reactions =>
      _data?.reactions ?? const <String, List<Reaction>>{};
  Map<String, Profile> get _profiles =>
      _data?.profiles ?? const <String, Profile>{};
  Map<String, List<String>> get _memberRoles =>
      _data?.memberRoles ?? const <String, List<String>>{};
  List<Role> get _roles => _data?.roles ?? const <Role>[];
  List<PinnedMessage> get _pins => _data?.pins ?? const <PinnedMessage>[];
  bool get _loading => _data == null || _data!.loading;
  bool get _hasMore => _data?.hasMore ?? false;
  int get _keyRotatedAt => _data?.keyRotatedAt ?? 0;
  String? get _error {
    if (_streamError != null) return _streamError;
    final error = _data?.error;
    return error == null ? null : '$error';
  }

  bool _isPinned(String id) => _data?.isPinned(id) ?? false;

  // _permissions is the active account's server-wide standing, used to hide
  // actions the engine would reject (fail closed until it loads).
  CommunityPermissions _permissions = const CommunityPermissions(
    permissions: 0,
    owner: false,
  );
  bool get _canPin => _permissions.can(PermBits.pinMessages);
  bool get _canSend => widget.channel.canInChannel(PermBits.sendMessages);
  bool get _canAttach => widget.channel.canInChannel(PermBits.attachFiles);
  bool get _canReact => widget.channel.canInChannel(PermBits.addReactions);

  // _quote is the message the composer is inline-quoting (NIP-C7), or null when
  // the next message is plain.
  Message? _quote;
  // _quotes resolves quote targets that are outside the loaded window via the
  // engine lookup (null = not found), so a quote block can still show its
  // excerpt. _quotesRequested dedupes the lookups. This is view-local: it is not
  // part of the shared timeline read model.
  final Map<String, Message?> _quotes = <String, Message?>{};
  final Set<String> _quotesRequested = <String>{};
  bool _sending = false;
  bool _hasInput = false;
  // _subject is the CORD-03 titled-post title for a forum Channel's composer.
  final TextEditingController _subject = TextEditingController();
  bool _hasSubject = false;
  // _forumPosts opens a forum Channel as its titled-post feed; switching it off
  // shows the plain timeline, which CORD-03 §2 keeps available as an alternate
  // view.
  bool _forumPosts = false;
  // _forumEmptyAutoLoads bounds how many older pages the feed pulls by itself
  // while the loaded window holds no titled post, so a chatter-heavy forum
  // cannot spin through its whole history on open.
  int _forumEmptyAutoLoads = 0;
  // _forumLoadScheduled keeps one auto-load callback in flight per frame.
  bool _forumLoadScheduled = false;
  // _pendingMedia are attachments uploaded (to Blossom) and ready to send with
  // the next message. _uploading gates the attach button while a pick is in
  // flight so a double tap does not upload twice.
  final List<MediaAttachment> _pendingMedia = <MediaAttachment>[];
  bool _uploading = false;
  final ImagePicker _picker = ImagePicker();
  // _typingUntil maps a channel member to the unix-millisecond instant their
  // typing indicator stops being live. It is view-local: typing is transient
  // realtime state that never belongs in the persisted read model.
  final Map<String, int> _typingUntil = <String, int>{};
  // _typingTimer fires at the soonest indicator deadline to prune it.
  Timer? _typingTimer;
  // _lastTypingSentAt throttles outbound typing indicators so a burst of
  // keystrokes sends at most one per _typingInterval.
  DateTime? _lastTypingSentAt;
  // One signal every 4s keeps the 8s receiver window (Armada's values) alive.
  static const Duration _typingInterval = Duration(seconds: 4);
  // _bottomThreshold is how close (in pixels, measured from the reversed list's
  // offset 0) counts as "at the newest message".
  static const double _bottomThreshold = 120;
  bool _loadingOlder = false;
  // _streamError is a local event-stream failure; it is merged into _error.
  String? _streamError;
  // _pendingBottom is true while a cold open has not yet received any message.
  // History is store-first, so the first paint can be empty and the tail arrives
  // on a later Sync event; without this the reader would land on the empty top
  // instead of the newest activity.
  bool _pendingBottom = false;
  // _initialSyncPending is true while a cold open's store-first page is still
  // empty and the channel's background catch-up has not reported back. It keeps
  // the view on a loading indicator so an empty channel is not shown as
  // "No messages yet" before the tail could arrive.
  bool _initialSyncPending = false;
  Timer? _initialSyncTimer;
  // _lastScrollOffset/_lastAtBottom track the reader's position independently
  // of the ScrollController's attachment, so a save after the list has detached
  // still has the real position. The timeline is a reversed list, so an offset
  // of 0 is the newest message.
  double _lastScrollOffset = 0;
  bool _lastAtBottom = true;
  // _newestActivityKey identifies the newest message/reply already rendered. A
  // live append at the tail inserts at the reversed list's start (the bottom),
  // which shifts every other row; the view shifts the offset by the growth to
  // keep the reader's place when they are not at the bottom.
  String _newestActivityKey = '';
  // _pendingInsertCorrection is an insert shift that arrived while the list was
  // scrolling; it is applied when the scroll settles so the correction does not
  // cancel the drag.
  double _pendingInsertCorrection = 0;
  // _showJumpToBottom fades the "jump to latest" button in while the reader is
  // scrolled up from the newest message.
  bool _showJumpToBottom = false;
  // _quoteJumps is the history of viewport positions visited by tapping
  // inline quotes, newest last. While it is not empty the bottom-right button
  // turns into "back": each tap restores the previous position and the last tap
  // returns the button to its jump-to-latest role.
  final List<_QuoteJump> _quoteJumps = <_QuoteJump>[];
  // _quoteBackInFlight keeps the button on screen while a back hop animates
  // past positions whose scroll ticks would otherwise hide it.
  bool _quoteBackInFlight = false;
  // _highlightId is the message the timeline jumped to, drawn with a highlight
  // until the view changes.
  String? _highlightId;
  StreamSubscription<Event>? _events;
  Timer? _reloadTimer;
  Timer? _rolesTimer;
  Timer? _reactionsTimer;

  /// _scrollKey identifies this channel's remembered scroll position. The "v2"
  /// suffix invalidates v1 offsets: the timeline is now reversed, so its offset
  /// is measured from the newest message instead of the oldest.
  String get _scrollKey => '${widget.community.id}/${widget.channel.id}/v2';

  @override
  void initState() {
    super.initState();
    // A forum opens thread-first, except for a message anchor (a mention jump):
    // that target may be an untitled message, which the feed filters out, so
    // open the plain timeline instead (CORD-03 §2 keeps it available).
    _forumPosts = widget.channel.isForum && widget.anchorId.isEmpty;
    _subject.addListener(_onSubjectChanged);
    // The repository already holds this channel's read model (or not); render it
    // and let the repository load/refresh. The initial load is deferred to a
    // post-frame callback because the repository notifies synchronously when a
    // request starts, and the listener must not run during this widget's build.
    _repo.addListener(_onRepoChanged);
    _loadFromCache();
    _pendingBottom =
        widget.anchorId.isEmpty && (_data == null || _messages.isEmpty);
    _markInitialSyncPending();
    _loadPermissions();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      if (widget.anchorId.isNotEmpty) {
        _loadFromAnchor();
        return;
      }
      _repo.ensure(widget.community.id, widget.channel.id).ignore();
    });
    _scroll.addListener(_onScroll);
    _input.addListener(_onInputChanged);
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

  /// _loadFromCache restores the scroll position for this channel from
  /// [ScrollMemory]; the data itself already lives in the repository.
  void _loadFromCache() {
    _newestActivityKey = _newestActivityKeyOf(_data);
    final remembered = ScrollMemory.get(_scrollKey);
    _lastScrollOffset = remembered?.offset ?? 0;
    _lastAtBottom = remembered?.atBottom ?? true;
    if (remembered != null) {
      _restoreScroll(remembered.offset, remembered.atBottom);
    }
  }

  /// _markInitialSyncPending shows a loading indicator while a cold open has no
  /// messages and the channel's background catch-up has not reported back. A
  /// timeout clears it so an unreachable relay cannot leave the view loading
  /// forever.
  void _markInitialSyncPending() {
    if (widget.anchorId.isNotEmpty || _messages.isNotEmpty) return;
    _initialSyncPending = true;
    _initialSyncTimer?.cancel();
    _initialSyncTimer = Timer(const Duration(seconds: 8), () {
      if (mounted) setState(() => _initialSyncPending = false);
    });
  }

  void _clearInitialSyncPending() {
    _initialSyncTimer?.cancel();
    _initialSyncTimer = null;
    if (_initialSyncPending) _initialSyncPending = false;
  }

  /// _onRepoChanged applies a repository update to the view.
  void _onRepoChanged() {
    if (!mounted) return;
    final data = _data;
    // A newer message or reply appeared at the chronological tail. The reversed
    // list renders that tail at offset 0, so an insertion shifts every row.
    final newest = _newestActivityKeyOf(data);
    final appended =
        _newestActivityKey.isNotEmpty &&
        newest.isNotEmpty &&
        newest != _newestActivityKey;
    _newestActivityKey = newest;
    final atBottom = _scroll.hasClients
        ? _scroll.position.pixels <= _bottomThreshold
        : _lastAtBottom;
    final oldMax = _scroll.hasClients ? _scroll.position.maxScrollExtent : 0.0;
    setState(() {});
    if (data == null) return;
    if (data.messages.isNotEmpty) _clearInitialSyncPending();
    // Resolve profiles/roles for whatever newly arrived, and land on the newest
    // message once a cold-open tail finally has content.
    _ensureQuotes(data.messages.map((message) => message.quoteId));
    _repo
        .ensureProfiles(
          widget.community.id,
          widget.channel.id,
          data.messages.map((message) => message.author),
        )
        .ignore();
    _repo
        .ensureMemberRoles(
          widget.community.id,
          widget.channel.id,
          data.messages.map((message) => message.author),
        )
        .ignore();
    if (!data.loading && data.messages.isNotEmpty) _markRead();
    if (_pendingBottom) {
      _maybeScrollPendingBottom();
    } else if (appended) {
      // Follow the conversation only when the reader is already at the newest
      // message; otherwise keep their reading position over the insertion.
      if (atBottom) {
        _scrollToBottom();
      } else {
        _preserveOnInsert(oldMax);
      }
    }
  }

  /// _newestActivityKeyOf identifies the newest message or threaded reply in
  /// [data] (time, then id), or '' when the timeline has no content yet.
  static String _newestActivityKeyOf(TimelineData? data) {
    if (data == null) return '';
    final message = data.messages.isEmpty ? null : data.messages.last;
    final reply = data.threadReplies.isEmpty ? null : data.threadReplies.last;
    if (message == null) return reply == null ? '' : '${reply.at}/${reply.id}';
    if (reply == null) return '${message.at}/${message.id}';
    if (reply.at > message.at) return '${reply.at}/${reply.id}';
    if (reply.at < message.at) return '${message.at}/${message.id}';
    return reply.id.compareTo(message.id) > 0
        ? '${reply.at}/${reply.id}'
        : '${message.at}/${message.id}';
  }

  @override
  void didUpdateWidget(covariant TimelineView oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.anchorId.isNotEmpty && widget.anchorId != oldWidget.anchorId) {
      // A message anchor may name an untitled root the feed hides; show the
      // plain timeline so the jump target is visible.
      _forumPosts = false;
      _loadFromAnchor();
    }
    // A viewer or another client can flip a Channel's presentation hint while
    // it is open (the app shell keeps the selected Channel fresh): follow the
    // new view instead of keeping the mode the Channel had on mount.
    if (widget.channel.isForum != oldWidget.channel.isForum) {
      _forumPosts = widget.channel.isForum;
      _forumEmptyAutoLoads = 0;
    }
  }

  @override
  void dispose() {
    // Save the final scroll position before the controller goes away, so a
    // later remount of this channel restores where the reader left off.
    _saveScroll();
    _repo.removeListener(_onRepoChanged);
    _events?.cancel();
    _reloadTimer?.cancel();
    _rolesTimer?.cancel();
    _reactionsTimer?.cancel();
    _typingTimer?.cancel();
    _initialSyncTimer?.cancel();
    _input.removeListener(_onInputChanged);
    _subject.removeListener(_onSubjectChanged);
    _subject.dispose();
    _inputFocus.dispose();
    _input.dispose();
    _scroll.dispose();
    super.dispose();
  }

  /// _saveScroll records the current scroll position for this channel.
  void _saveScroll() {
    final hasClients = _scroll.hasClients;
    final offset = hasClients ? _scroll.position.pixels : _lastScrollOffset;
    final atBottom = hasClients
        ? _scroll.position.pixels <= _bottomThreshold
        : _lastAtBottom;
    ScrollMemory.put(_scrollKey, offset, atBottom);
  }

  /// _onInputChanged rebuilds only when the field flips between empty and
  /// non-empty, so the touch send button can scale in/out (GUI-55). It also
  /// announces (throttled) that the account is typing while the field has text.
  void _onInputChanged() {
    final hasInput = _input.hasContent;
    if (hasInput != _hasInput) setState(() => _hasInput = hasInput);
    if (hasInput) {
      _maybeSendTyping();
    } else {
      // Reset so the next typing session announces immediately.
      _lastTypingSentAt = null;
    }
  }

  /// _onSubjectChanged rebuilds only when the forum title flips between empty
  /// and non-empty, so a title-only post can enable the touch send button.
  void _onSubjectChanged() {
    final hasSubject = _subject.text.trim().isNotEmpty;
    if (hasSubject != _hasSubject) setState(() => _hasSubject = hasSubject);
  }

  /// _maybeSendTyping publishes a typing indicator at most once per
  /// [_typingInterval] while the composer has input. It is best-effort: a
  /// failure is swallowed because the indicator expires on its own.
  void _maybeSendTyping() {
    final now = DateTime.now();
    final last = _lastTypingSentAt;
    if (last != null && now.difference(last) < _typingInterval) return;
    _lastTypingSentAt = now;
    widget.api
        .sendTyping(community: widget.community.id, channel: widget.channel.id)
        .catchError((Object _) {});
  }

  /// _onTyping records a remote typing indicator and schedules its expiry.
  /// [until] is a unix-millisecond instant.
  void _onTyping(String author, int until) {
    final now = DateTime.now().millisecondsSinceEpoch;
    if (until <= now) return;
    setState(() => _typingUntil[author] = until);
    _scheduleTypingExpiry();
    // A typer may have no message loaded yet; resolve their name so the
    // indicator shows a display name rather than an npub placeholder.
    _repo.ensureProfiles(widget.community.id, widget.channel.id, <String>[
      author,
    ]).ignore();
  }

  /// _clearTyping drops an author's indicator once their message arrives.
  void _clearTyping(String author) {
    if (_typingUntil.remove(author) == null) return;
    setState(() {});
    _scheduleTypingExpiry();
  }

  /// _scheduleTypingExpiry arms one timer for the soonest indicator deadline.
  void _scheduleTypingExpiry() {
    _typingTimer?.cancel();
    if (_typingUntil.isEmpty) return;
    final soonest = _typingUntil.values.reduce((a, b) => a < b ? a : b);
    final now = DateTime.now().millisecondsSinceEpoch;
    final delay = Duration(milliseconds: (soonest - now).clamp(1, 60000));
    _typingTimer = Timer(delay, _pruneTyping);
  }

  /// _pruneTyping drops expired indicators and re-arms for the next deadline.
  void _pruneTyping() {
    if (!mounted) return;
    final now = DateTime.now().millisecondsSinceEpoch;
    setState(() => _typingUntil.removeWhere((_, until) => until <= now));
    _scheduleTypingExpiry();
  }

  /// _typingLabel renders the bottom-of-chat indicator for the current typers,
  /// or null when nobody is typing.
  String? _typingLabel(AppLocalizations l) {
    if (_typingUntil.isEmpty) return null;
    final names = _typingUntil.keys.map(_displayName).toList();
    if (names.length == 1) return l.typingOne(names.first);
    if (names.length == 2) return l.typingTwo(names[0], names[1]);
    return l.typingMany(names.length);
  }

  void _onEvent(Event event) {
    switch (event.whichEvent()) {
      case Event_Event.message:
        final message = Message.fromEvent(event.message);
        if (message.channel != widget.channel.id) return;
        // A message supersedes its author's typing indicator.
        _clearTyping(message.author);
        _append(message);
      case Event_Event.typing:
        final typing = event.typing;
        if (typing.channel != widget.channel.id) return;
        // Never show the account its own indicator.
        if (typing.author == widget.api.activeAccount) return;
        _onTyping(typing.author, typing.until.toInt());
      case Event_Event.edition:
        // A Pin List is a Control Plane edition; reload the pin bar when one
        // for this community folds in. Roles ride the same control plane, so a
        // role edit refreshes author colors too (GUI-42).
        if (event.edition.community != widget.community.id) return;
        _repo.refreshPins(widget.community.id, widget.channel.id).ignore();
        _scheduleRolesReload();
      case Event_Event.refounded:
        if (event.refounded.community != widget.community.id) return;
        _scheduleRolesReload();
      case Event_Event.sync:
        // The engine reports a channel catch-up (and full/state syncs) here,
        // always, even when it stored nothing. Only this channel's own catch-up
        // (channel-scoped) may clear the cold-open loading state: a
        // community-level sync is not about this channel's store-first page.
        // stored == 0 means the store-first page was the whole truth, so an
        // empty page is genuinely empty (reloading would re-trigger the sync);
        // stored > 0 keeps the loading state through the reload, or
        // "No messages yet" flashes before the new tail lands.
        if (event.sync.community != widget.community.id) return;
        final channelScoped = event.sync.channel == widget.channel.id;
        if (channelScoped && event.sync.stored == 0) {
          setState(_clearInitialSyncPending);
        } else if (event.sync.stored > 0) {
          _scheduleReload();
        }
      case Event_Event.ready:
        // A newly adopted session: reopen the stored page so backfilled history
        // that is no longer emitted as MessageEvents (GUI-26) appears.
        if (event.ready.community != widget.community.id) return;
        _scheduleReload();
      case Event_Event.threadReply:
        // A live reply changes the grouped rows and the root's reply count.
        if (event.threadReply.channel != widget.channel.id) return;
        _scheduleReload();
      case Event_Event.reaction:
        // A live reaction changes the target message's pills; refetch that
        // target's tallies (the engine owns the dedupe/latest-wins logic).
        if (event.reaction.channel != widget.channel.id) return;
        _scheduleReactionsReload();
      case Event_Event.profiles:
        // The engine refreshed some authors' kind-0 metadata in the background;
        // re-resolve the ones this timeline shows.
        _repo.refreshProfiles(
          widget.community.id,
          widget.channel.id,
          event.profiles.pubkeys,
        );
      default:
        return;
    }
  }

  /// _scheduleReload coalesces bursts of sync/ready events into one reload so
  /// a noisy first sync does not thrash the list.
  void _scheduleReload() {
    _reloadTimer?.cancel();
    _reloadTimer = Timer(const Duration(milliseconds: 300), () {
      if (mounted) _load(silent: true);
    });
  }

  /// _scheduleRolesReload coalesces the burst of Edition events a first sync
  /// produces into a single roles/members reload (GUI-42).
  void _scheduleRolesReload() {
    _rolesTimer?.cancel();
    _rolesTimer = Timer(const Duration(milliseconds: 300), () {
      if (!mounted) return;
      _repo.refreshRoles(widget.community.id, widget.channel.id).ignore();
    });
  }

  /// _scheduleReactionsReload coalesces a burst of reaction events into one
  /// tallies refetch.
  void _scheduleReactionsReload() {
    _reactionsTimer?.cancel();
    _reactionsTimer = Timer(const Duration(milliseconds: 200), () {
      if (!mounted) return;
      _repo.refreshReactions(widget.community.id, widget.channel.id).ignore();
    });
  }

  /// _loadReactions refetches the reaction tallies through the repository.
  Future<void> _loadReactions() =>
      _repo.refreshReactions(widget.community.id, widget.channel.id);

  /// _showReactors lists the accounts that reacted with [reaction]. The pill is
  /// the list's trigger; retracting our own reaction lives inside the sheet.
  Future<void> _showReactors(Reaction reaction) async {
    try {
      await _repo.ensureProfiles(
        widget.community.id,
        widget.channel.id,
        reaction.reactors,
      );
    } catch (_) {
      // Names fall back to the npub placeholder.
    }
    if (!mounted) return;
    await showReactionReactors(
      context,
      reaction: reaction,
      self: widget.api.activeAccount,
      profileOf: (pubkey) => _profiles[pubkey],
      onOpenProfile: _openProfile,
      onRemove: _canReact && reaction.mine
          ? () => _retractReaction(reaction)
          : null,
    );
  }

  /// _retractReaction removes this account's own reaction from [reaction]'s pill.
  Future<void> _retractReaction(Reaction reaction) async {
    if (!_canReact || reaction.mineId.isEmpty) return;
    try {
      await widget.api.retractReaction(
        community: widget.community.id,
        channel: widget.channel.id,
        id: reaction.mineId,
      );
      await _loadReactions();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.react, '$error'))),
      );
    }
  }

  /// _addReaction sends the picked reaction to [message].
  Future<void> _addReaction(Message message, ReactionOption option) async {
    if (!_canReact) return;
    try {
      await widget.api.sendReaction(
        community: widget.community.id,
        channel: widget.channel.id,
        target: message.id,
        targetAuthor: message.author,
        content: option.content,
        emojiUrl: option.url,
      );
      await _loadReactions();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.react, '$error'))),
      );
    }
  }

  /// _copyMessageText copies the message body to the clipboard so users can
  /// quote it outside the app.
  Future<void> _copyMessageText(Message message) async {
    final l = AppLocalizations.of(context);
    final messenger = ScaffoldMessenger.of(context);
    try {
      await Clipboard.setData(ClipboardData(text: message.content));
      if (!mounted) return;
      messenger.showSnackBar(SnackBar(content: Text(l.copied)));
    } catch (error) {
      if (!mounted) return;
      messenger.showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.copyText, '$error'))),
      );
    }
  }

  /// _copyEventJson copies the decrypted rumor's JSON to the clipboard, so users
  /// can inspect what the engine actually decrypted (for debugging and for
  /// interoperability reports). The message menu offers it in every build.
  Future<void> _copyEventJson(Message message) async {
    final l = AppLocalizations.of(context);
    final messenger = ScaffoldMessenger.of(context);
    if (message.id.isEmpty) {
      messenger.showSnackBar(SnackBar(content: Text(l.eventJsonUnavailable)));
      return;
    }
    try {
      final json = await widget.api.rawEvent(
        community: widget.community.id,
        channel: widget.channel.id,
        id: message.id,
      );
      if (!mounted) return;
      if (json == null || json.isEmpty) {
        messenger.showSnackBar(SnackBar(content: Text(l.eventJsonUnavailable)));
        return;
      }
      await Clipboard.setData(ClipboardData(text: json));
      messenger.showSnackBar(SnackBar(content: Text(l.copied)));
    } catch (error) {
      if (!mounted) return;
      messenger.showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.copyEventJson, '$error'))),
      );
    }
  }

  /// _ensureMemberRoles resolves role ids only for the given authors, so opening
  /// a channel never loads the whole memberlist (perf; a community may have 100k
  /// members).
  Future<void> _ensureMemberRoles(Iterable<String> authors) =>
      _repo.ensureMemberRoles(widget.community.id, widget.channel.id, authors);

  void _append(Message message) {
    if (!mounted) return;
    final before = _messages.length;
    _repo.append(widget.community.id, widget.channel.id, message);
    if (_messages.length == before) return;
    _markRead();
    _appendProfilesAndRoles(message);
    // Scrolling is handled by _onRepoChanged, which knows whether the message
    // landed at the tail and whether the reader was already at the bottom.
  }

  /// _appendProfilesAndRoles resolves the author metadata for a live message.
  void _appendProfilesAndRoles(Message message) {
    _repo.ensureProfiles(widget.community.id, widget.channel.id, <String>[
      message.author,
    ]).ignore();
    _ensureMemberRoles(<String>[message.author]).ignore();
    _ensureQuotes(<String>[message.quoteId]);
  }

  /// _maybeScrollPendingBottom lands on the newest message once a cold open
  /// finally has content (the first store-first History page can be empty).
  void _maybeScrollPendingBottom() {
    if (!_pendingBottom || _messages.isEmpty) return;
    _pendingBottom = false;
    _scrollToBottom();
  }

  /// _scrollToBottom jumps to the newest message. The timeline is reversed, so
  /// offset 0 is exactly the bottom: one jump lands there and no later extent
  /// estimate can move it.
  void _scrollToBottom() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients) return;
      _scroll.jumpTo(0);
    });
  }

  /// _preserveOnInsert keeps the reader's place when a new tail item is inserted
  /// into the reversed list. The insertion grows the content at offset 0, which
  /// shifts every existing offset by its height, so shift the reader with it.
  /// A jumpTo cancels an in-flight drag, so while the list is scrolling the
  /// correction is queued and applied when the scroll settles.
  void _preserveOnInsert(double oldMax) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients) return;
      final delta = _scroll.position.maxScrollExtent - oldMax;
      if (delta <= 0) return;
      if (_scroll.position.isScrollingNotifier.value) {
        _pendingInsertCorrection += delta;
        return;
      }
      _scroll.jumpTo(_scroll.position.pixels + delta);
    });
  }

  /// _applyPendingInsertCorrection lands a correction that arrived mid-scroll.
  void _applyPendingInsertCorrection() {
    if (_pendingInsertCorrection == 0) return;
    final correction = _pendingInsertCorrection;
    _pendingInsertCorrection = 0;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients) return;
      // If the reader reached the bottom meanwhile, following the newest
      // message wins over restoring the old anchor.
      if (_scroll.position.pixels <= _bottomThreshold) return;
      _scroll.jumpTo(_scroll.position.pixels + correction);
    });
  }

  /// _restoreScroll returns the reader to the remembered position: the newest
  /// message when they were at the bottom, otherwise the saved offset (measured
  /// from the bottom).
  void _restoreScroll(double offset, bool atBottom) {
    if (atBottom) {
      _scrollToBottom();
      return;
    }
    _scrollToOffset(offset);
  }

  void _scrollToOffset(double offset, [int attempt = 0]) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients) return;
      final target = offset.clamp(0.0, _scroll.position.maxScrollExtent);
      _scroll.jumpTo(target);
      if (attempt < 3 && _scroll.position.pixels < offset) {
        WidgetsBinding.instance.scheduleFrame();
        _scrollToOffset(offset, attempt + 1);
      }
    });
  }

  /// _markRead advances the persisted read marker to the newest visible
  /// activity: the newest top-level message or threaded reply, whichever is
  /// later (THREADS_TODO §3.5). An empty channel still records "opened now":
  /// the channel list treats a channel with no read marker as never opened
  /// (unread), so viewing an empty channel must mark it read (GUI-70).
  void _markRead() {
    var at = 0;
    if (_messages.isNotEmpty) at = _messages.last.at;
    if (_threadReplies.isNotEmpty && _threadReplies.last.at > at) {
      at = _threadReplies.last.at;
    }
    if (at == 0) at = DateTime.now().millisecondsSinceEpoch;
    // Fire-and-forget: a failed marker persist rolls back inside the API, so
    // there is nothing to retry here and no error to surface.
    unawaited(
      widget.api
          .setReadMarker(
            community: widget.community.id,
            channel: widget.channel.id,
            at: at,
          )
          .catchError((Object _) {}),
    );
  }

  /// _onScroll tracks the reader's position for the cache. Auto-loading older
  /// history is NOT done here: loading while the finger is down appends rows at
  /// the top, and correcting the offset would cancel the in-flight drag
  /// (Flutter's `ScrollPosition.jumpTo` calls `goIdle`). It runs on scroll end
  /// instead (see _onScrollEnd).
  void _onScroll() {
    if (!_scroll.hasClients) return;
    _lastScrollOffset = _scroll.position.pixels;
    _lastAtBottom = _scroll.position.pixels <= _bottomThreshold;
    _syncJumpToBottom();
  }

  /// _syncJumpToBottom shows the "jump to latest" button exactly while the
  /// reader is away from the newest message.
  void _syncJumpToBottom() {
    final show = !_lastAtBottom;
    if (show != _showJumpToBottom && mounted) {
      setState(() => _showJumpToBottom = show);
    }
  }

  /// _scheduleSyncJumpToBottom re-checks the button after a content-size change
  /// (a new page or a live message), which changes maxScrollExtent without a
  /// scroll tick. It runs after the frame because the notification fires during
  /// layout.
  void _scheduleSyncJumpToBottom() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients) return;
      _lastAtBottom = _scroll.position.pixels <= _bottomThreshold;
      _syncJumpToBottom();
    });
  }

  /// _scrollToLatest returns to the newest message from the floating button.
  /// The reversed list's bottom is offset 0, so the animation has an exact
  /// target.
  Future<void> _scrollToLatest() async {
    if (!_scroll.hasClients) return;
    await _scroll.animateTo(
      0,
      duration: const Duration(milliseconds: 250),
      curve: Curves.easeOut,
    );
  }

  /// _onScrollEnd loads older history once the scroll has settled at the top.
  /// With the reversed list older rows append at the far end, so the reader's
  /// viewport does not move when the page lands.
  void _onScrollEnd(ScrollEndNotification notification) {
    _applyPendingInsertCorrection();
    if (notification.metrics.pixels >=
        notification.metrics.maxScrollExtent - _bottomThreshold) {
      _loadOlder();
    }
  }

  /// _loadOlder appends the previous page through the repository. The reversed
  /// list grows at the top, so no offset correction is needed.
  Future<void> _loadOlder() async {
    if (_loadingOlder || !_hasMore || _messages.isEmpty) return;
    final hadFirst = _messages.length;
    setState(() => _loadingOlder = true);
    try {
      await _repo.loadOlder(widget.community.id, widget.channel.id);
      if (!mounted) return;
      setState(() => _loadingOlder = false);
      if (_messages.length != hadFirst) {
        final fresh = _messages.take(_messages.length - hadFirst);
        _repo
            .ensureProfiles(
              widget.community.id,
              widget.channel.id,
              fresh.map((message) => message.author),
            )
            .ignore();
        _ensureMemberRoles(fresh.map((message) => message.author)).ignore();
        _ensureQuotes(fresh.map((message) => message.quoteId));
      }
    } catch (_) {
      // Older history is advisory; allow a later retry.
      if (mounted) setState(() => _loadingOlder = false);
    }
  }

  /// _displayName prefers the author's profile label, then an npub placeholder.
  String _displayName(String pubkey) {
    final label = _profiles[pubkey]?.label ?? '';
    return label.isNotEmpty ? label : shortNpub(pubkey);
  }

  /// _openProfile is every chat author entry point (avatar, author name, and
  /// tapped `@mention`): the same member sheet the member list uses, with its
  /// profile header and staff actions.
  Future<void> _openProfile(String pubkey) {
    if (pubkey.isEmpty) return Future<void>.value();
    return showMemberSheet(
      context,
      api: widget.api,
      community: widget.community.id,
      pubkey: pubkey,
      profile: _profiles[pubkey],
    );
  }

  Future<void> _load({bool silent = false}) async {
    try {
      await _repo.refreshMessages(
        widget.community.id,
        widget.channel.id,
        silent: silent,
      );
    } catch (_) {
      // The repository carries the error into the view state.
      return;
    }
    if (!mounted) return;
    // Enter on the newest message, like any chat client. A silent reload keeps
    // the reader's position. If the store-first first page was empty, keep
    // _pendingBottom so the tail arriving on a later Sync event still lands on
    // the newest message.
    if (!silent) {
      if (_messages.isNotEmpty) {
        _pendingBottom = false;
        _scrollToBottom();
      }
    } else {
      _maybeScrollPendingBottom();
    }
  }

  /// _loadFromAnchor opens the timeline at the anchor message (a mention jump):
  /// it loads the anchor and the newer messages after it, highlights the anchor,
  /// and scrolls to the top so it is on screen.
  Future<void> _loadFromAnchor() async {
    setState(() => _highlightId = widget.anchorId);
    try {
      await _repo.loadFromAnchor(
        widget.community.id,
        widget.channel.id,
        widget.anchorId,
        widget.anchorAt,
      );
    } catch (_) {
      // The repository carries the error into the view state.
    }
    if (!mounted) return;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _scroll.hasClients) _scroll.jumpTo(0);
    });
  }

  /// _loadPins refreshes the channel's CORD-04 §7 Pin List through the
  /// repository.
  Future<void> _loadPins() =>
      _repo.refreshPins(widget.community.id, widget.channel.id);

  /// _loadPermissions reads the active account's standing so the pin actions
  /// are only offered to members holding PIN_MESSAGES. It fails closed.
  Future<void> _loadPermissions() async {
    try {
      final permissions = await widget.api.permissions(widget.community.id);
      if (!mounted) return;
      setState(() => _permissions = permissions);
    } catch (_) {
      // Leave the actions hidden until a later load succeeds.
    }
  }

  /// _togglePin pins or unpins a message depending on its current state.
  Future<void> _togglePin(Message message) async {
    if (!_canPin) return;
    final pinned = _isPinned(message.id);
    final l = AppLocalizations.of(context);
    try {
      if (pinned) {
        await widget.api.unpinMessage(
          community: widget.community.id,
          channel: widget.channel.id,
          message: message.id,
        );
      } else {
        await widget.api.pinMessage(
          community: widget.community.id,
          channel: widget.channel.id,
          message: message.id,
        );
      }
      await _loadPins();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text((pinned ? l.unpinFailed : l.pinFailed)('$error')),
        ),
      );
    }
  }

  /// _openPins shows the channel's pinned messages in a bottom sheet.
  void _openPins() {
    final l = AppLocalizations.of(context);
    final pins = _pins;
    showModalBottomSheet<void>(
      context: context,
      builder: (sheetContext) {
        if (pins.isEmpty) {
          return SafeArea(
            child: Padding(
              padding: const EdgeInsets.all(24),
              child: Text(l.noPinnedMessages),
            ),
          );
        }
        return SafeArea(
          child: ListView.builder(
            shrinkWrap: true,
            itemCount: pins.length,
            itemBuilder: (context, index) =>
                _buildPinRow(l, pins[index], sheetContext),
          ),
        );
      },
    );
  }

  /// _buildPinRow renders one pinned message the way the timeline renders a
  /// post — avatar, author name, timestamp and the full body (links, mentions,
  /// custom emoji and Blossom media) — so the pinned list reads like the chat
  /// instead of a list of truncated titles. The row is an [InkWell] over a
  /// transparent [Material], like a message row, so hovering tints its whole
  /// background.
  Widget _buildPinRow(
    AppLocalizations l,
    PinnedMessage pin,
    BuildContext sheetContext,
  ) {
    final author = authorLabel(pin.author, _profiles[pin.author]);
    final authorColor = _authorColor(pin.author);
    const avatarRadius = 19.0;
    return HoverBuilder(
      builder: (context, hovering) => Material(
        type: MaterialType.transparency,
        child: InkWell(
          key: Key('pin-row-${pin.id}'),
          onTap: () => _jumpToPin(pin, sheetContext),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(12, 12, 4, 12),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                InkWell(
                  customBorder: const CircleBorder(),
                  onTap: () => _openProfile(pin.author),
                  child: UserAvatar(
                    pubkey: pin.author,
                    profile: _profiles[pin.author],
                    radius: avatarRadius,
                  ),
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Row(
                        children: [
                          Flexible(
                            child: InkWell(
                              onTap: () => _openProfile(pin.author),
                              child: Text(
                                author.name,
                                overflow: TextOverflow.ellipsis,
                                style: Theme.of(context).textTheme.labelLarge
                                    ?.copyWith(
                                      fontSize: 15,
                                      color: authorColor,
                                      fontWeight: author.placeholder
                                          ? FontWeight.normal
                                          : FontWeight.bold,
                                    ),
                              ),
                            ),
                          ),
                          const SizedBox(width: 8),
                          Text(
                            _formatTime(pin.time),
                            style: Theme.of(context).textTheme.labelSmall
                                ?.copyWith(color: AppTheme.muted(context)),
                          ),
                        ],
                      ),
                      MessageBody(
                        content: pin.content,
                        api: widget.api,
                        emojis: pin.emojis,
                        style: Theme.of(
                          context,
                        ).textTheme.bodyMedium?.copyWith(fontSize: 15),
                        onResolveReference: widget.api.resolveReference,
                        onResolveMention: (pubkey) => widget.api.mentionLabel(
                          pubkey,
                          community: widget.community.id,
                        ),
                        onOpenMention: _openProfile,
                        onJoinInvite: _joinInvite,
                        isMember: widget.isMember,
                        onOpenCommunity: widget.onOpenCommunity,
                      ),
                    ],
                  ),
                ),
                if (_canPin)
                  IconButton(
                    icon: const Icon(Icons.push_pin_outlined),
                    tooltip: l.unpinMessage,
                    onPressed: () {
                      Navigator.of(sheetContext).pop();
                      _unpinByID(pin.id);
                    },
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  /// _jumpToPin closes the pinned list and moves the timeline to the pinned
  /// message itself: it highlights the row like a mention jump and scrolls it
  /// into view. The pin may sit outside the loaded page, so a miss loads the
  /// timeline around it first.
  Future<void> _jumpToPin(PinnedMessage pin, BuildContext sheetContext) async {
    Navigator.of(sheetContext).pop();
    if (!mounted) return;
    setState(() => _highlightId = pin.id);
    if (_messageById(pin.id) == null) {
      try {
        await _repo.loadFromAnchor(
          widget.community.id,
          widget.channel.id,
          pin.id,
          pin.at,
        );
      } catch (_) {
        // The repository carries the error into the view state.
      }
      if (!mounted) return;
    }
    WidgetsBinding.instance.addPostFrameCallback((_) => _revealRow(pin.id, 0));
  }

  /// _unpinByID unpins a message from the sheet by its rumor id.
  Future<void> _unpinByID(String id) async {
    final l = AppLocalizations.of(context);
    try {
      await widget.api.unpinMessage(
        community: widget.community.id,
        channel: widget.channel.id,
        message: id,
      );
      await _loadPins();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.unpinFailed('$error'))));
    }
  }

  /// _insertEmoji places a custom emoji's `:shortcode:` token at the caret.
  /// The picker closes first, then focus returns so typing can continue.
  void _insertEmoji(String shortcode) {
    if (!mounted) return;
    _input.insertText(':$shortcode:');
    _inputFocus.requestFocus();
  }

  Future<void> _send() async {
    if (!_canSend) return;
    final text = _input.wireContent.trim();
    final subject = _subject.text.trim();
    if (_sending ||
        (text.isEmpty && _pendingMedia.isEmpty && subject.isEmpty)) {
      return;
    }
    final quote = _quote;
    final media = List<MediaAttachment>.of(_pendingMedia);
    setState(() => _sending = true);
    try {
      final emojis = await widget.api.usedEmojiFavorites(text);
      final message = await widget.api.sendMessage(
        community: widget.community.id,
        channel: widget.channel.id,
        text: text,
        quoteId: quote?.id ?? '',
        quoteAuthor: quote?.author ?? '',
        subject: subject,
        media: media,
        roleMentions: _input.roleMentions,
        emojis: emojis,
      );
      _input.clear();
      _subject.clear();
      // Touch platforms drop focus so the keyboard does not cover the message
      // that was just posted (web/desktop keep focus for Enter-to-send).
      dismissKeyboardAfterSend();
      _lastTypingSentAt = null;
      if (mounted) {
        setState(() {
          _pendingMedia.clear();
          if (quote != null) _quote = null;
        });
      }
      _append(message);
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(AppLocalizations.of(context).sendFailed('$error')),
        ),
      );
    } finally {
      if (mounted) setState(() => _sending = false);
    }
  }

  /// _pickImage selects an image, uploads it to Blossom through the Go worker
  /// (encrypted), and queues the resulting attachment for the next message.
  Future<void> _pickImage() async {
    if (!_canAttach || _uploading) return;
    final l = AppLocalizations.of(context);
    final XFile? selected;
    try {
      selected = await _picker.pickImage(source: ImageSource.gallery);
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.attachFailed('$error'))));
      }
      return;
    }
    if (selected == null || !mounted) return;
    final file = selected;
    setState(() => _uploading = true);
    try {
      final bytes = await file.readAsBytes();
      final mime = file.mimeType ?? _mimeFor(file.name);
      // Reserve the image's footprint on every client (NIP-92 dim), so a
      // message with an attachment does not change height when bytes arrive.
      final dim = await imageDimFromBytes(bytes);
      final ref = await widget.api.uploadMedia(
        contentType: mime,
        data: bytes,
        encrypt: true,
      );
      if (!mounted) return;
      setState(() {
        _pendingMedia.add(
          MediaAttachment(
            url: ref.url,
            mime: mime,
            name: file.name,
            size: bytes.length,
            dim: dim,
            algorithm: ref.encrypted ? 'aes-gcm' : '',
            key: ref.key,
            nonce: ref.nonce,
            hash: ref.hash,
          ),
        );
        _uploading = false;
      });
    } catch (error) {
      if (!mounted) return;
      setState(() => _uploading = false);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.attachFailed('$error'))));
    }
  }

  /// _removePendingMedia drops one queued attachment before it is sent.
  void _removePendingMedia(int index) {
    setState(() => _pendingMedia.removeAt(index));
  }

  /// _mimeFor infers an image MIME type from a filename extension.
  String _mimeFor(String name) {
    final dot = name.lastIndexOf('.');
    if (dot < 0) return 'application/octet-stream';
    final mime = mimeFromExt(name.substring(dot + 1));
    return mime.isEmpty ? 'application/octet-stream' : mime;
  }

  /// _messageById finds a loaded message by rumor id, or null when it is
  /// outside the current window.
  Message? _messageById(String id) {
    for (final message in _messages) {
      if (message.id == id) return message;
    }
    return null;
  }

  /// _startQuote arms the composer to inline-quote a message (NIP-C7) and
  /// focuses the input so the user can keep typing.
  void _startQuote(Message message) {
    if (!_canSend) return;
    setState(() => _quote = message);
    _inputFocus.requestFocus();
  }

  /// _cancelQuote drops the pending quote so the next message is plain.
  void _cancelQuote() {
    if (_quote == null) return;
    setState(() => _quote = null);
  }

  /// _excerpt collapses text to a single-line preview of at most [max]
  /// characters, for a quote block.
  String _excerpt(String text, int max) {
    final collapsed = text.replaceAll(RegExp(r'\s+'), ' ').trim();
    if (collapsed.length <= max) return collapsed;
    return '${collapsed.substring(0, max)}…';
  }

  /// _ensureQuotes resolves any quote targets not already loaded, so a quote
  /// block can show the quoted excerpt even when the target is outside the
  /// loaded window. Missing targets are cached as null and never re-requested.
  Future<void> _ensureQuotes(Iterable<String> ids) async {
    for (final id in ids.toSet()) {
      if (id.isEmpty ||
          _quotes.containsKey(id) ||
          _quotesRequested.contains(id)) {
        continue;
      }
      _quotesRequested.add(id);
      try {
        final message = await widget.api.messageById(
          community: widget.community.id,
          channel: widget.channel.id,
          id: id,
        );
        if (!mounted) return;
        setState(() => _quotes[id] = message);
        if (message != null) {
          _repo.ensureProfiles(widget.community.id, widget.channel.id, <String>[
            message.author,
          ]).ignore();
        }
      } catch (_) {
        // Leave unresolved; the block falls back to the q tag's author.
      }
    }
  }

  /// _quoteOriginal prefers the loaded message, then the engine-resolved quote.
  Message? _quoteOriginal(String id) => _messageById(id) ?? _quotes[id];

  /// _jumpToQuote scrolls the quoted message into view and highlights it
  /// (quoting is a reply, so tapping the quote goes to the replied-to post).
  /// The reader's current position is pushed onto [_quoteJumps] first, so the
  /// floating button can walk back through quote hops.
  void _jumpToQuote(String id) {
    // Only a target inside the loaded window can actually be revealed; tapping
    // a quote whose post is unavailable must not arm a back step.
    final canReveal = _messageById(id) != null;
    setState(() {
      if (canReveal) {
        _quoteJumps.add(
          _QuoteJump(
            offset: _scroll.hasClients
                ? _scroll.position.pixels
                : _lastScrollOffset,
            highlightId: _highlightId,
          ),
        );
      }
      _highlightId = id;
    });
    WidgetsBinding.instance.addPostFrameCallback((_) => _revealRow(id, 0));
  }

  /// _quoteBack returns to the position where the most recent quote was tapped
  /// and drops that step. Emptying the history restores the normal
  /// jump-to-latest button.
  Future<void> _quoteBack() async {
    if (_quoteJumps.isEmpty) return;
    final target = _quoteJumps.removeLast();
    final atBottom = target.offset <= _bottomThreshold;
    setState(() {
      _highlightId = target.highlightId;
      _quoteBackInFlight = !atBottom;
      // Mirror the destination so the button keeps its correct role during the
      // animation instead of flickering through an intermediate state.
      _lastAtBottom = atBottom;
      _showJumpToBottom = !atBottom;
    });
    if (!_scroll.hasClients) {
      if (mounted) setState(() => _quoteBackInFlight = false);
      return;
    }
    await _scroll.animateTo(
      target.offset.clamp(0.0, _scroll.position.maxScrollExtent),
      duration: const Duration(milliseconds: 250),
      curve: Curves.easeOut,
    );
    if (!mounted) return;
    setState(() => _quoteBackInFlight = false);
  }

  /// _revealRow scrolls the row for [id] into view. The row may not be built
  /// yet (a lazily-built ListView only keeps the viewport plus a cache), so on
  /// the first pass it jumps proportionally to the row's position and retries
  /// after the list has built it.
  void _revealRow(String id, int attempt) {
    if (!mounted) return;
    final ctx = _rowKeys[id]?.currentContext;
    if (ctx != null) {
      Scrollable.ensureVisible(
        ctx,
        alignment: 0.15,
        duration: const Duration(milliseconds: 250),
        curve: Curves.easeInOut,
      );
      return;
    }
    if (attempt > 0 || !_scroll.hasClients) return;
    final items = _layout();
    final index = items.indexWhere((item) => item.message?.key == id);
    if (index < 0) return;
    // The rendered list is reversed (index 0 is the newest/bottom), so a
    // chronological index maps to `length - 1 - index` from the bottom.
    final displayIndex = items.length - 1 - index;
    final max = _scroll.position.maxScrollExtent;
    _scroll.jumpTo(max * (displayIndex / items.length));
    WidgetsBinding.instance.addPostFrameCallback((_) => _revealRow(id, 1));
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final typing = _typingLabel(l);
    final posts = widget.channel.isForum && _forumPosts;
    return Column(
      children: [
        if (_pins.isNotEmpty) _buildPinsBar(l),
        if (widget.channel.isForum) _buildForumModeBar(l),
        Expanded(
          child: posts
              ? _buildForumPosts(l)
              : Stack(
                  children: [
                    Positioned.fill(child: _buildTimeline()),
                    Positioned(
                      right: 16,
                      bottom: 16,
                      child: _buildJumpToBottom(l),
                    ),
                  ],
                ),
        ),
        // The feed is thread-first, so its "New Post" dialog owns posting; the
        // plain timeline keeps the chat composer (with the optional title).
        if (!posts) ...[
          if (typing != null) _buildTypingRow(l, typing),
          // const Divider(height: 1),
          if (_canSend) _buildComposer(l) else _buildReadOnlyNotice(l),
        ],
      ],
    );
  }

  /// _buildForumModeBar switches a forum Channel between its titled-post feed
  /// (the default) and the plain timeline (CORD-03 §2), and carries the feed's
  /// "New post" affordance.
  Widget _buildForumModeBar(AppLocalizations l) {
    return Padding(
      key: const Key('timeline-forum-mode'),
      padding: const EdgeInsets.fromLTRB(12, 6, 12, 2),
      child: Row(
        children: [
          ChoiceChip(
            key: const Key('timeline-forum-posts'),
            label: Text(l.forumPosts),
            selected: _forumPosts,
            onSelected: (_) => setState(() => _forumPosts = true),
          ),
          const SizedBox(width: 8),
          ChoiceChip(
            key: const Key('timeline-forum-timeline'),
            label: Text(l.forumTimeline),
            selected: !_forumPosts,
            onSelected: (_) => setState(() => _forumPosts = false),
          ),
          const Spacer(),
          if (_forumPosts && _canSend)
            FilledButton.tonalIcon(
              key: const Key('forum-new-post'),
              onPressed: _sending ? null : _createForumPost,
              icon: const Icon(Icons.add, size: 18),
              label: Text(l.newPost),
            ),
        ],
      ),
    );
  }

  /// _buildLoadingStatus names what the open channel is waiting for: the
  /// session/plane open, or the first history page from relays. A cold open on
  /// a slow relay is seconds long, so it accounts for itself.
  Widget _buildLoadingStatus(AppLocalizations l) {
    if (_loading) {
      return LoadingStatus(
        label: l.openingChannel(widget.channel.displayName),
        detail: l.syncingMessages,
      );
    }
    return LoadingStatus(label: l.syncingMessages);
  }

  /// _buildForumPosts renders the thread-first feed (CORD-03 §2): titled roots
  /// as post cards, most recent activity first, each opening onto its thread.
  /// The plain timeline stays one chip away.
  Widget _buildForumPosts(AppLocalizations l) {
    if (_loading || (_initialSyncPending && _messages.isEmpty)) {
      return _buildLoadingStatus(l);
    }
    if (_error != null) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(_error!, textAlign: TextAlign.center),
        ),
      );
    }
    final lastReplyAt = <String, int>{};
    for (final reply in _threadReplies) {
      if (reply.at > (lastReplyAt[reply.root] ?? 0)) {
        lastReplyAt[reply.root] = reply.at;
      }
    }
    final posts =
        <Message>[
          for (final message in _messages)
            if (message.subject.isNotEmpty) message,
        ]..sort((a, b) {
          final byActivity = _postActivity(
            b,
            lastReplyAt,
          ).compareTo(_postActivity(a, lastReplyAt));
          if (byActivity != 0) return byActivity;
          final byTime = b.at.compareTo(a.at);
          return byTime != 0 ? byTime : b.id.compareTo(a.id);
        });
    _scheduleForumEmptyLoad(posts.isEmpty);
    if (posts.isEmpty && !_hasMore) {
      return Center(child: Text(l.forumNoPosts));
    }
    return NotificationListener<ScrollNotification>(
      onNotification: (notification) {
        // Discord-like feed: reaching the end pulls the next older page.
        if (notification.metrics.extentAfter < 400) _loadOlder();
        return false;
      },
      child: ListView.builder(
        key: const Key('forum-post-list'),
        padding: const EdgeInsets.symmetric(vertical: 4),
        itemCount: posts.length + 1,
        itemBuilder: (context, index) {
          if (index == posts.length) return _buildForumPostsFooter(l);
          final post = posts[index];
          return _buildForumPostRow(l, post, lastReplyAt[post.id] ?? 0);
        },
      ),
    );
  }

  /// _postActivity is a post's newest activity: its own time or its newest
  /// loaded reply, whichever is later.
  int _postActivity(Message post, Map<String, int> lastReplyAt) {
    final replyAt = lastReplyAt[post.id] ?? 0;
    return replyAt > post.at ? replyAt : post.at;
  }

  /// _buildForumPostRow is one feed card: title, body excerpt, author and the
  /// reply/time summary, mirroring a Discord forum's post row.
  Widget _buildForumPostRow(AppLocalizations l, Message post, int lastReplyAt) {
    final theme = Theme.of(context);
    final muted = AppTheme.muted(context);
    final author = authorLabel(post.author, _profiles[post.author]);
    final replies = _threadCounts[post.id] ?? 0;
    final activity = lastReplyAt > post.at ? lastReplyAt : post.at;
    final body = post.content.trim();
    final metaStyle = theme.textTheme.labelSmall?.copyWith(color: muted);
    return InkWell(
      key: Key('forum-post-${post.id}'),
      onTap: () => _openForumPost(post),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 12, 12, 12),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            UserAvatar(
              pubkey: post.author,
              profile: _profiles[post.author],
              radius: 16,
            ),
            const SizedBox(width: 12),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    post.subject,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: theme.textTheme.titleMedium?.copyWith(
                      fontWeight: FontWeight.bold,
                    ),
                  ),
                  if (body.isNotEmpty) ...[
                    const SizedBox(height: 2),
                    Text(
                      body,
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.bodySmall?.copyWith(color: muted),
                    ),
                  ],
                  const SizedBox(height: 6),
                  Row(
                    children: [
                      Flexible(
                        child: Text(
                          author.name,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: theme.textTheme.labelSmall?.copyWith(
                            color: _authorColor(post.author),
                            fontWeight: author.placeholder
                                ? FontWeight.normal
                                : FontWeight.w600,
                          ),
                        ),
                      ),
                      if (replies > 0) ...[
                        Text(' · ', style: metaStyle),
                        Text(l.threadReplies(replies), style: metaStyle),
                      ],
                      Text(' · ', style: metaStyle),
                      Text(_formatPostActivity(activity), style: metaStyle),
                    ],
                  ),
                ],
              ),
            ),
            const SizedBox(width: 8),
            Icon(Icons.chevron_right, size: 20, color: muted),
          ],
        ),
      ),
    );
  }

  /// _openForumPost opens a post's thread; a host without thread navigation
  /// (the standalone screen) falls back to the message actions sheet.
  void _openForumPost(Message post) {
    final open = widget.onOpenThread;
    if (open != null) {
      open(post);
    } else {
      _showMessageActions(post);
    }
  }

  /// _buildForumPostsFooter is the feed's paging affordance. It spins while a
  /// page loads and disappears once no older history remains.
  Widget _buildForumPostsFooter(AppLocalizations l) {
    if (_loadingOlder) {
      return Padding(
        padding: const EdgeInsets.symmetric(vertical: 16),
        child: Center(
          child: LoadingStatus(compact: true, label: l.loadingOlderPosts),
        ),
      );
    }
    if (!_hasMore) return const SizedBox(height: 16);
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 12),
      child: Center(
        child: TextButton(
          key: const Key('forum-load-older'),
          onPressed: _loadOlder,
          child: Text(l.loadOlderPosts),
        ),
      ),
    );
  }

  /// _scheduleForumEmptyLoad pulls older pages while the loaded window holds no
  /// titled post, so a forum whose newest page is untitled chatter still shows
  /// its older posts instead of a premature empty state. The cap keeps one open
  /// from scanning an unbounded history.
  void _scheduleForumEmptyLoad(bool empty) {
    if (!empty) {
      _forumEmptyAutoLoads = 0;
      return;
    }
    if (!_hasMore ||
        _loadingOlder ||
        _forumLoadScheduled ||
        _forumEmptyAutoLoads >= _forumEmptyAutoLoadLimit) {
      return;
    }
    _forumLoadScheduled = true;
    _forumEmptyAutoLoads++;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _forumLoadScheduled = false;
      if (!mounted || !_forumPosts || !widget.channel.isForum) return;
      if (_hasMore && !_loadingOlder) _loadOlder();
    });
  }

  /// _formatPostActivity shows a feed row's last activity: a time for today,
  /// a short date for anything older.
  String _formatPostActivity(int at) {
    final time = DateTime.fromMillisecondsSinceEpoch(at);
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day);
    final day = DateTime(time.year, time.month, time.day);
    if (day == today) return _formatTime(time);
    return MaterialLocalizations.of(context).formatShortDate(time);
  }

  /// _createForumPost is the forum feed's New Post flow (CORD-03 §2/§3): a
  /// dialog asks for the title every feed row needs plus an optional body, and
  /// the created post opens its thread, as a Discord forum post does.
  Future<void> _createForumPost() async {
    if (!_canSend) return;
    final draft = await showDialog<({String title, String body})>(
      context: context,
      builder: (_) => const _NewForumPostDialog(),
    );
    if (draft == null || !mounted) return;
    setState(() => _sending = true);
    try {
      final emojis = await widget.api.usedEmojiFavorites(draft.body);
      final message = await widget.api.sendMessage(
        community: widget.community.id,
        channel: widget.channel.id,
        text: draft.body,
        subject: draft.title,
        emojis: emojis,
      );
      if (!mounted) return;
      _append(message);
      final open = widget.onOpenThread;
      if (open != null) {
        open(message);
      } else {
        // No thread navigation (standalone screen): show the new root in the
        // plain timeline, where a titled post also renders.
        setState(() => _forumPosts = false);
        _scrollToBottom();
        WidgetsBinding.instance.addPostFrameCallback(
          (_) => _revealRow(message.id, 1),
        );
      }
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.sendFailed('$error'))));
    } finally {
      if (mounted) setState(() => _sending = false);
    }
  }

  /// _buildJumpToBottom fades a small button in at the bottom-right of the
  /// timeline while the reader is scrolled away from the newest message. After
  /// a quote jump it becomes a back button, visible regardless of scroll
  /// position, that walks back through the quote-hop history.
  Widget _buildJumpToBottom(AppLocalizations l) {
    final canGoBack = _quoteJumps.isNotEmpty;
    final visible = canGoBack || _quoteBackInFlight || _showJumpToBottom;
    return AnimatedOpacity(
      opacity: visible ? 1 : 0,
      duration: const Duration(milliseconds: 150),
      curve: Curves.easeOut,
      child: IgnorePointer(
        ignoring: !visible,
        child: FloatingActionButton.small(
          key: const Key('timeline-jump-to-bottom'),
          heroTag: null,
          tooltip: canGoBack ? l.backToQuote : l.scrollToLatest,
          onPressed: canGoBack ? _quoteBack : _scrollToLatest,
          child: Icon(canGoBack ? Icons.u_turn_left : Icons.arrow_downward),
        ),
      ),
    );
  }

  /// _buildTypingRow is the "X is typing…" line pinned at the bottom of the
  /// chat, just above the composer.
  Widget _buildTypingRow(AppLocalizations l, String label) {
    final theme = Theme.of(context);
    return Padding(
      key: const Key('timeline-typing'),
      padding: const EdgeInsets.fromLTRB(16, 2, 16, 2),
      child: Align(
        alignment: Alignment.centerLeft,
        child: Text(
          label,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: theme.textTheme.bodySmall?.copyWith(
            color: AppTheme.muted(context),
            fontStyle: FontStyle.italic,
          ),
        ),
      ),
    );
  }

  /// _buildReadOnlyNotice replaces the composer in a Channel where the account
  /// lacks SEND_MESSAGES (CORD-04 §8), so a read-only Channel reads as such
  /// instead of offering an input whose send would fail.
  Widget _buildReadOnlyNotice(AppLocalizations l) {
    return ColoredBox(
      key: const Key('timeline-read-only'),
      color: Theme.of(context).colorScheme.surface,
      child: SafeArea(
        top: false,
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: Row(
            children: [
              Icon(
                Icons.lock_outline,
                size: 18,
                color: AppTheme.muted(context),
              ),
              const SizedBox(width: 8),
              Expanded(
                child: Text(
                  l.channelReadOnly,
                  style: Theme.of(context).textTheme.bodySmall?.copyWith(
                    color: AppTheme.muted(context),
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// _buildComposer is the message input bar (GUI-55): chrome-free (no border,
  /// surface background that takes the message hover tint while focused), a
  /// faint hint, and platform-specific send. Web and desktop hide the button
  /// and send on Enter (Shift+Enter breaks the line);
  /// touch platforms reveal the button only while the field is non-empty.
  Widget _buildComposer(AppLocalizations l) {
    final theme = Theme.of(context);
    final keyboard = isPointerKeyboardPlatform();
    final field = MentionField(
      fieldKey: const Key('timeline-input'),
      controller: _input,
      focusNode: _inputFocus,
      api: widget.api,
      community: widget.community.id,
      minLines: 1,
      maxLines: keyboard ? null : 5,
      keyboardType: TextInputType.multiline,
      // The platform's own action never submits: web/desktop send via the
      // Enter shortcut below, touch sends via the button. Newline keeps the
      // return key honest so Shift+Enter (and mobile Return) insert a break.
      textInputAction: TextInputAction.newline,
      decoration: InputDecoration(
        hintText: l.messageIn(widget.channel.displayName),
        hintStyle: TextStyle(color: AppTheme.muted(context)),
        // The global input theme has explicit border styles for every state,
        // so a lone `border: none` is overridden once the field is focused.
        border: InputBorder.none,
        enabledBorder: InputBorder.none,
        focusedBorder: InputBorder.none,
        disabledBorder: InputBorder.none,
        errorBorder: InputBorder.none,
        focusedErrorBorder: InputBorder.none,
        filled: false,
        isDense: true,
        contentPadding: const EdgeInsets.symmetric(horizontal: 8, vertical: 10),
      ),
      onSubmitted: keyboard ? null : (_) => _send(),
    );
    // The bar carries the whole field's background: surface at rest, the same
    // tint a hovered chat message gets while typing. Listening to the focus
    // node keeps just this bar rebuilding.
    return ListenableBuilder(
      listenable: _inputFocus,
      builder: (context, _) => ColoredBox(
        key: const Key('timeline-composer'),
        color: _inputFocus.hasFocus
            ? theme.hoverColor
            : theme.colorScheme.surface,
        child: SafeArea(
          top: false,
          child: Padding(
            padding: const EdgeInsets.all(8),
            // The whole composer is one tap region: tapping emoji, attach,
            // send, a pending attachment, or the quote preview must not count
            // as an outside tap and dismiss the field mid-interaction.
            child: KeyboardDismissOnTapOutside(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  if (widget.channel.isForum) _buildSubjectField(l),
                  if (_quote != null) _buildQuotePreview(l, _quote!),
                  if (_pendingMedia.isNotEmpty) _buildPendingMedia(l),
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.end,
                    children: [
                      EmojiPickerButton(
                        api: widget.api,
                        buttonKey: const Key('timeline-emoji'),
                        onSelected: _insertEmoji,
                      ),
                      if (_canAttach)
                        IconButton(
                          key: const Key('timeline-attach'),
                          tooltip: l.attachImage,
                          onPressed: _uploading ? null : _pickImage,
                          icon: _uploading
                              ? const SizedBox(
                                  width: 18,
                                  height: 18,
                                  child: CircularProgressIndicator(
                                    strokeWidth: 2,
                                  ),
                                )
                              : const Icon(Icons.image_outlined),
                        ),
                      Expanded(
                        child: keyboard ? _wrapKeyboardSend(field) : field,
                      ),
                      _sendButton(
                        visible:
                            !keyboard &&
                            (_hasInput ||
                                _hasSubject ||
                                _pendingMedia.isNotEmpty),
                      ),
                    ],
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }

  /// _buildSubjectField is the forum Channel's title input (CORD-03 §3): the
  /// next message carries the subject tag and becomes a titled post.
  Widget _buildSubjectField(AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(48, 0, 8, 4),
      child: TextField(
        key: const Key('timeline-subject'),
        controller: _subject,
        minLines: 1,
        maxLines: 1,
        textInputAction: TextInputAction.next,
        style: Theme.of(context).textTheme.titleMedium,
        decoration: InputDecoration(
          hintText: l.postTitleHint,
          hintStyle: TextStyle(color: AppTheme.muted(context)),
          border: InputBorder.none,
          isDense: true,
          contentPadding: const EdgeInsets.symmetric(
            horizontal: 8,
            vertical: 8,
          ),
        ),
      ),
    );
  }

  /// _wrapKeyboardSend makes plain Enter send and Shift+Enter fall through to
  /// the default newline (GUI-55). The activator matches only with no
  /// modifiers, so Shift+Enter is left to the text editing shortcuts.
  Widget _wrapKeyboardSend(Widget field) {
    return Shortcuts(
      shortcuts: const <ShortcutActivator, Intent>{
        SingleActivator(LogicalKeyboardKey.enter): _SendMessageIntent(),
      },
      child: Actions(
        actions: <Type, Action<Intent>>{
          _SendMessageIntent: CallbackAction<_SendMessageIntent>(
            onInvoke: (_) {
              _send();
              return null;
            },
          ),
        },
        child: field,
      ),
    );
  }

  /// _buildPendingMedia shows the attachments queued for the next message, each
  /// removable before sending.
  Widget _buildPendingMedia(AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.only(bottom: 8),
      child: Align(
        alignment: Alignment.centerLeft,
        child: Wrap(
          spacing: 8,
          runSpacing: 8,
          children: [
            for (var i = 0; i < _pendingMedia.length; i++)
              InputChip(
                key: Key('timeline-attachment-$i'),
                avatar: const Icon(Icons.image_outlined, size: 16),
                label: Text(
                  _pendingMedia[i].name.isEmpty
                      ? l.attachImage
                      : _pendingMedia[i].name,
                ),
                onDeleted: () => _removePendingMedia(i),
              ),
          ],
        ),
      ),
    );
  }

  /// _sendButton is the touch send affordance (GUI-55): it scales in while the
  /// field has text and out when it empties. Web/desktop never show it.
  Widget _sendButton({required bool visible}) {
    return AnimatedSwitcher(
      duration: const Duration(milliseconds: 150),
      transitionBuilder: (child, animation) =>
          ScaleTransition(scale: animation, child: child),
      child: visible
          ? Padding(
              key: const ValueKey<String>('timeline-send-visible'),
              padding: const EdgeInsets.only(left: 8),
              child: IconButton.filled(
                key: const Key('timeline-send'),
                style: AppTheme.filledControlStyle(context),
                onPressed: _sending ? null : _send,
                icon: const Icon(Icons.send),
              ),
            )
          : const SizedBox.shrink(),
    );
  }

  Widget _buildTimeline() {
    final l = AppLocalizations.of(context);
    // Keep the loading indicator while a cold open's store-first page is empty
    // and its catch-up has not reported back, so an empty channel is not shown
    // as "No messages yet" before the tail could arrive.
    if (_loading || (_initialSyncPending && _messages.isEmpty)) {
      return _buildLoadingStatus(l);
    }
    if (_error != null) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(_error!, textAlign: TextAlign.center),
        ),
      );
    }
    if (_messages.isEmpty && _threadReplies.isEmpty) {
      return Center(child: Text(l.noMessages));
    }
    final items = _layout();
    // The list is reversed: index 0 is the newest item at the bottom, so the
    // newest message is always at offset 0 and the "load older" control (which
    // belongs above the oldest message) is the last item.
    final display = items.reversed.toList(growable: false);
    final header = (_hasMore || _loadingOlder) ? 1 : 0;
    return NotificationListener<ScrollMetricsNotification>(
      onNotification: (notification) {
        // Content-size changes (a live message, a page at the top) move the
        // content without a scroll tick, so refresh the jump button here too.
        if (notification.depth == 0) _scheduleSyncJumpToBottom();
        return false;
      },
      child: NotificationListener<ScrollEndNotification>(
        onNotification: (notification) {
          _onScrollEnd(notification);
          return false;
        },
        child: ListView.builder(
          controller: _scroll,
          reverse: true,
          padding: const EdgeInsets.symmetric(vertical: 12),
          itemCount: display.length + header,
          itemBuilder: (context, index) {
            if (index >= display.length) {
              return _buildOlderHeader(l);
            }
            final item = display[index];
            if (item.keyRotated) {
              return _buildKeyRotatedDivider(l);
            }
            if (item.day != null) {
              return _buildDateDivider(l, item.day!);
            }
            if (item.thread != null) {
              return _buildThreadGroupRow(item.thread!);
            }
            final row = KeyedSubtree(
              key: _rowKeys.putIfAbsent(item.message!.key, () => GlobalKey()),
              child: _buildMessageRow(l, item.message!, item.showHeader),
            );
            if (_highlightId != null && item.message!.key == _highlightId) {
              final scheme = Theme.of(context).colorScheme;
              return Container(
                key: Key('timeline-highlight-${item.message!.key}'),
                decoration: BoxDecoration(
                  color: scheme.primary.withValues(alpha: 0.12),
                  border: Border(
                    left: BorderSide(color: scheme.primary, width: 3),
                  ),
                ),
                child: row,
              );
            }
            return row;
          },
        ),
      ),
    );
  }

  /// _buildThreadGroupRow is the timeline's grouped reply row: a run of
  /// consecutive replies to one root collapses into a compact one-line thread
  /// preview. The root (OP) message — a small avatar plus its content, with
  /// `nostr:npub...` mentions rendered as `@name` — takes the flexible left
  /// side, and the thread summary (the thread icon, the thread's total reply
  /// count and the commenters' avatars with a `+k` overflow badge, plus an
  /// unread dot) sits at the right edge. Tapping it opens the thread
  /// (THREADS_TODO §3.3).
  Widget _buildThreadGroupRow(_ThreadGroup group) {
    final authors = <String>[];
    for (final reply in group.replies) {
      if (!authors.contains(reply.author)) authors.add(reply.author);
    }
    // The count is the whole thread's reply count, not just this run's.
    final count = _threadCounts[group.root] ?? group.replies.length;
    final unread =
        group.replies.last.at >
        widget.api.readMarker(widget.community.id, widget.channel.id);
    final root = _rootMessageFor(group);
    final rootAuthor = root?.author ?? group.replies.first.rootAuthor;
    final primary = Theme.of(context).colorScheme.primary;
    return InkWell(
      key: Key('thread-aggregate-${group.root}-${group.replies.first.id}'),
      onTap: () => _openThreadGroup(group),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(12, 6, 12, 6),
        child: Row(
          children: [
            // The OP (root) message: its avatar, then one ellipsised line of
            // its content. Mentions resolve to `@name` (MessageBody); reference
            // cards are suppressed so the preview stays one line. The content
            // is flexible, pushing the thread summary to the right edge.
            UserAvatar(
              pubkey: rootAuthor,
              profile: _profiles[rootAuthor],
              radius: _threadOpAvatarRadius,
            ),
            const SizedBox(width: 8),
            Expanded(
              child: MessageBody(
                content: root?.content ?? '',
                api: widget.api,
                emojis: root?.emojis ?? const <String, String>{},
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: Theme.of(context).textTheme.bodyMedium,
                onResolveMention: (pubkey) => widget.api.mentionLabel(
                  pubkey,
                  community: widget.community.id,
                ),
                onOpenMention: _openProfile,
              ),
            ),
            const SizedBox(width: 12),
            // Thread summary: icon, the thread's total reply count and the
            // commenter avatars.
            const Icon(Icons.forum_outlined, size: 16),
            const SizedBox(width: 6),
            Text(
              '$count',
              style: Theme.of(
                context,
              ).textTheme.bodyMedium?.copyWith(color: primary),
            ),
            if (authors.isNotEmpty) ...[
              const SizedBox(width: 8),
              _buildCommenterAvatars(authors),
            ],
            if (unread)
              Container(
                key: Key('thread-unread-${group.root}'),
                margin: const EdgeInsets.only(left: 8),
                width: 8,
                height: 8,
                decoration: BoxDecoration(
                  color: AppTheme.unread(context),
                  shape: BoxShape.circle,
                ),
              ),
          ],
        ),
      ),
    );
  }

  /// _buildCommenterAvatars renders a small overlapping stack of the distinct
  /// commenters for a grouped thread row. Up to [_threadCommenterAvatarMax]
  /// avatars are shown; any beyond that collapse into a trailing `+k` badge.
  Widget _buildCommenterAvatars(List<String> authors) {
    final shown = authors.take(_threadCommenterAvatarMax).toList();
    final hidden = authors.length - shown.length;
    const double radius = 9;
    const double overlap = 6;
    const double size = radius * 2;
    final cells = shown.length + (hidden > 0 ? 1 : 0);
    return SizedBox(
      width: size + (cells - 1) * (size - overlap),
      height: size,
      child: Stack(
        children: [
          for (var i = 0; i < shown.length; i++)
            Positioned(
              left: i * (size - overlap),
              child: UserAvatar(
                pubkey: shown[i],
                profile: _profiles[shown[i]],
                radius: radius,
              ),
            ),
          if (hidden > 0)
            Positioned(
              left: shown.length * (size - overlap),
              child: Container(
                width: size,
                height: size,
                alignment: Alignment.center,
                decoration: BoxDecoration(
                  color: Theme.of(context).colorScheme.surfaceContainerHighest,
                  shape: BoxShape.circle,
                ),
                child: Text(
                  '+$hidden',
                  style: Theme.of(context).textTheme.labelSmall?.copyWith(
                    fontSize: 9,
                    color: AppTheme.muted(context),
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }

  /// _rootMessageFor returns the root message of a grouped thread row when it
  /// is present in the loaded page, or null when it lies outside the window.
  Message? _rootMessageFor(_ThreadGroup group) {
    for (final message in _messages) {
      if (message.id == group.root) return message;
    }
    return null;
  }

  /// _openThreadGroup opens a grouped row's thread, resolving the root message
  /// from the loaded page (or a minimal placeholder when the root is not in the
  /// current window).
  void _openThreadGroup(_ThreadGroup group) {
    final root =
        _rootMessageFor(group) ??
        Message(
          community: widget.community.id,
          channel: widget.channel.id,
          author: group.replies.first.rootAuthor,
          content: '',
          at: group.replies.first.at,
          expiresAt: 0,
          id: group.root,
        );
    widget.onOpenThread?.call(root);
  }

  /// _layout turns the message list into date dividers and grouped rows.
  /// Consecutive messages by one author within [_groupWindowMs] collapse so the
  /// avatar and name appear once, like the reference client. Threaded replies
  /// are merged by (at, id) and collapsed into one grouped row per consecutive
  /// run of the same root; a top-level message between them splits the run
  /// (THREADS_TODO §3.3). A "KEY ROTATED" divider is inserted where events cross
  /// the current epoch's rotation time (CORD-06).
  List<_TimelineItem> _layout() {
    final items = <_TimelineItem>[];
    final entries = <_TimelineEntry>[
      for (final message in _messages) _TimelineEntry.message(message),
      for (final reply in _threadReplies) _TimelineEntry.reply(reply),
    ]..sort(_compareEntries);

    DateTime? lastDay;
    Message? prev;
    var keyRotatedShown = false;

    bool addDay(DateTime time) {
      final day = DateTime(time.year, time.month, time.day);
      if (lastDay == null || day != lastDay) {
        items.add(_TimelineItem.divider(day));
        lastDay = day;
        return true;
      }
      return false;
    }

    var index = 0;
    while (index < entries.length) {
      final entry = entries[index];
      if (entry.reply != null) {
        final root = entry.reply!.root;
        final group = <ThreadReply>[];
        while (index < entries.length &&
            entries[index].reply != null &&
            entries[index].reply!.root == root) {
          group.add(entries[index].reply!);
          index++;
        }
        final first = group.first;
        if (addDay(first.time)) prev = null;
        if (!keyRotatedShown &&
            _keyRotatedAt > 0 &&
            first.at >= _keyRotatedAt) {
          items.add(_TimelineItem.keyRotated());
          keyRotatedShown = true;
        }
        items.add(
          _TimelineItem.thread(_ThreadGroup(root: root, replies: group)),
        );
        prev = null;
        continue;
      }
      final message = entry.message!;
      if (addDay(message.time)) prev = null;
      if (!keyRotatedShown &&
          _keyRotatedAt > 0 &&
          message.at >= _keyRotatedAt) {
        items.add(_TimelineItem.keyRotated());
        keyRotatedShown = true;
        prev = null;
      }
      final showHeader =
          prev == null ||
          prev.author != message.author ||
          message.at - prev.at > _groupWindowMs;
      items.add(_TimelineItem.message(message, showHeader));
      prev = message;
      index++;
    }
    return items;
  }

  static int _compareEntries(_TimelineEntry a, _TimelineEntry b) {
    if (a.at != b.at) return a.at.compareTo(b.at);
    return a.id.compareTo(b.id);
  }

  Widget _buildDateDivider(AppLocalizations l, DateTime day) {
    return _buildDivider(l, _formatDay(l, day));
  }

  /// _buildKeyRotatedDivider marks where the community's key rotated (CORD-06),
  /// the same shape as a date divider so the timeline stays visually coherent.
  Widget _buildKeyRotatedDivider(AppLocalizations l) {
    return _buildDivider(
      l,
      l.keyRotated,
      key: const Key('timeline-key-rotated'),
    );
  }

  Widget _buildDivider(AppLocalizations l, String label, {Key? key}) {
    return Padding(
      key: key,
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
      child: Row(
        children: [
          const Expanded(child: Divider(height: 1)),
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 8),
            child: Text(
              label,
              style: Theme.of(
                context,
              ).textTheme.labelSmall?.copyWith(color: AppTheme.muted(context)),
            ),
          ),
          const Expanded(child: Divider(height: 1)),
        ],
      ),
    );
  }

  /// _buildMessageRow renders one flat message. The avatar and author header
  /// show only for the first message of a group ([showHeader]). Every row (a
  /// group header or a continuation) reveals its own action toolbar on hover at
  /// the row's right edge; the row is an [InkWell], so hovering tints the whole
  /// post like standard Material. On touch platforms there is no hover toolbar
  /// and a tap on the row opens the same actions in a sheet (GUI-31).
  Widget _buildMessageRow(
    AppLocalizations l,
    Message message,
    bool showHeader,
  ) {
    const avatarSize = 38.0;
    final hoverMenus = revealMenusOnHover();
    final author = authorLabel(message.author, _profiles[message.author]);
    final authorColor = _authorColor(message.author);
    return HoverBuilder(
      // The Material/InkWell wraps the whole row — including the floating
      // toolbar — so a pointer hover tints the entire post and stays lit while
      // the pointer is over the toolbar.
      builder: (context, hovering) => Material(
        type: MaterialType.transparency,
        child: InkWell(
          onTap: () {
            if (widget.onOpenThread != null) {
              widget.onOpenThread!(message);
            } else if (!hoverMenus) {
              _showMessageActions(message);
            }
          },
          // Touch platforms move the pin/unpin sheet to a long-press now that a
          // tap opens the thread (THREADS_TODO §3.1); web/desktop keep the
          // hover menu.
          onLongPress: (!hoverMenus && widget.onOpenThread != null)
              ? () => _showMessageActions(message)
              : null,
          child: Stack(
            children: [
              Padding(
                padding: EdgeInsets.fromLTRB(12, showHeader ? 12 : 4, 12, 4),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    SizedBox(
                      width: avatarSize,
                      child: showHeader
                          // The header row is kept text-height (GUI-50); the avatar is
                          // nudged down a few pixels so it reads as centred on the
                          // author name instead of floating above it (GUI-59).
                          ? Padding(
                              padding: const EdgeInsets.only(
                                top: _avatarTopInset,
                              ),
                              child: InkWell(
                                customBorder: const CircleBorder(),
                                onTap: () => _openProfile(message.author),
                                child: UserAvatar(
                                  pubkey: message.author,
                                  profile: _profiles[message.author],
                                  radius: avatarSize / 2,
                                ),
                              ),
                            )
                          // A grouped continuation has no avatar or name, so its
                          // timestamp sits in the avatar gutter: always on touch
                          // (there is no hover), on hover for pointer platforms.
                          : (hovering || !hoverMenus)
                          ? Align(
                              alignment: Alignment.centerRight,
                              child: Text(
                                _formatTime(message.time),
                                style: Theme.of(context).textTheme.labelSmall
                                    ?.copyWith(color: AppTheme.muted(context)),
                              ),
                            )
                          : null,
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          if (showHeader)
                            Row(
                              children: [
                                Flexible(
                                  child: InkWell(
                                    onTap: () => _openProfile(message.author),
                                    child: Text(
                                      author.name,
                                      overflow: TextOverflow.ellipsis,
                                      style: Theme.of(context)
                                          .textTheme
                                          .labelLarge
                                          ?.copyWith(
                                            fontSize: 15,
                                            color: authorColor,
                                            fontWeight: author.placeholder
                                                ? FontWeight.normal
                                                : FontWeight.bold,
                                          ),
                                    ),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Text(
                                  _formatTime(message.time),
                                  style: Theme.of(context).textTheme.labelSmall
                                      ?.copyWith(
                                        color: AppTheme.muted(context),
                                      ),
                                ),
                              ],
                            ),
                          if (message.subject.isNotEmpty)
                            Padding(
                              key: Key('message-subject-${message.key}'),
                              padding: const EdgeInsets.only(bottom: 4),
                              child: Text(
                                message.subject,
                                style: Theme.of(context).textTheme.titleMedium
                                    ?.copyWith(fontWeight: FontWeight.bold),
                              ),
                            ),
                          if (message.quoteId.isNotEmpty)
                            _buildQuoteBlock(l, message),
                          MessageBody(
                            content: message.content,
                            api: widget.api,
                            emojis: message.emojis,
                            attachments: message.media,
                            roleMentions: message.roleMentions,
                            style: Theme.of(
                              context,
                            ).textTheme.bodyMedium?.copyWith(fontSize: 15),
                            onResolveReference: widget.api.resolveReference,
                            onResolveMention: (pubkey) =>
                                widget.api.mentionLabel(
                                  pubkey,
                                  community: widget.community.id,
                                ),
                            onOpenMention: _openProfile,
                            onJoinInvite: _joinInvite,
                            isMember: widget.isMember,
                            onOpenCommunity: widget.onOpenCommunity,
                          ),
                          ReactionBar(
                            reactions:
                                _reactions[message.id] ?? const <Reaction>[],
                            onShowReactors: (reaction) =>
                                _showReactors(reaction),
                          ),
                          if ((_threadCounts[message.id] ?? 0) > 0)
                            _buildRepliesChip(l, message),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
              if (hoverMenus)
                Positioned(
                  top: showHeader ? 8 : 2,
                  right: 20,
                  child: HoverReveal(
                    visible: hovering,
                    child: _buildHoverActions(l, message),
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }

  /// _buildHoverActions is the floating message toolbar — quote, add reaction,
  /// and the overflow menu — revealed at the row's right edge on hover. It is
  /// built for every message, including a grouped continuation, so each post
  /// has its own controls (GUI-31).
  Widget _buildHoverActions(AppLocalizations l, Message message) {
    return Material(
      color: Theme.of(context).colorScheme.surface,
      borderRadius: BorderRadius.circular(8),
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 2),
        // Keep the toolbar to one text line so it floats compactly at the
        // row's top-right.
        child: SizedBox(
          height: 22,
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (_canReact)
                ReactionAddButton(
                  options: reactionOptions(emojis: message.emojis),
                  api: widget.api,
                  onSelected: (option) => _addReaction(message, option),
                ),
              const SizedBox(width: 4),
              // The quote and reaction triggers sit to the left of the overflow
              // menu and reveal on hover; touch platforms use the actions
              // sheet.
              if (_canSend)
                IconButton(
                  key: Key('message-quote-action-${message.key}'),
                  tooltip: l.quoteMessage,
                  padding: EdgeInsets.zero,
                  icon: Icon(
                    Icons.format_quote,
                    size: 18,
                    color: AppTheme.muted(context),
                  ),
                  style: IconButton.styleFrom(
                    minimumSize: Size.zero,
                    padding: EdgeInsets.zero,
                    tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                  ),
                  onPressed: () => _startQuote(message),
                ),
              const SizedBox(width: 4),
              PopupMenuButton<String>(
                key: Key('message-menu-${message.key}'),
                tooltip: l.others,
                padding: EdgeInsets.zero,
                position: PopupMenuPosition.under,
                icon: const Icon(Icons.more_horiz, size: 18),
                style: IconButton.styleFrom(
                  minimumSize: Size.zero,
                  padding: EdgeInsets.zero,
                  tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                ),
                onSelected: (value) {
                  if (value == 'pin') {
                    _togglePin(message);
                  } else if (value == 'copy_text') {
                    _copyMessageText(message);
                  } else if (value == 'copy_event_json') {
                    _copyEventJson(message);
                  }
                },
                itemBuilder: (context) {
                  final pinned = _isPinned(message.id);
                  return <PopupMenuEntry<String>>[
                    if (_canPin)
                      PopupMenuItem<String>(
                        value: 'pin',
                        child: Row(
                          children: [
                            Icon(
                              pinned ? Icons.push_pin_outlined : Icons.push_pin,
                              size: 18,
                            ),
                            const SizedBox(width: 8),
                            Text(pinned ? l.unpinMessage : l.pinMessage),
                          ],
                        ),
                      ),
                    // Copy the plain message body; available in every build.
                    PopupMenuItem<String>(
                      value: 'copy_text',
                      child: Row(
                        children: [
                          const Icon(Icons.copy, size: 18),
                          const SizedBox(width: 8),
                          Text(l.copyText),
                        ],
                      ),
                    ),
                    // Inspect the decrypted rumor the engine holds. Available in
                    // every build so users can report what was actually
                    // decrypted.
                    PopupMenuItem<String>(
                      value: 'copy_event_json',
                      child: Row(
                        children: [
                          const Icon(Icons.copy_all, size: 18),
                          const SizedBox(width: 8),
                          Text(l.copyEventJson),
                        ],
                      ),
                    ),
                  ];
                },
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// _buildRepliesChip is the small "N replies" affordance under a root
  /// message; tapping it opens the thread (THREADS_TODO §3.3).
  Widget _buildRepliesChip(AppLocalizations l, Message message) {
    return Padding(
      padding: const EdgeInsets.only(top: 4),
      child: InkWell(
        key: Key('message-replies-${message.id}'),
        onTap: () => widget.onOpenThread?.call(message),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Icon(
              Icons.forum_outlined,
              size: 14,
              color: AppTheme.muted(context),
            ),
            const SizedBox(width: 4),
            Text(
              l.threadReplies(_threadCounts[message.id] ?? 0),
              style: Theme.of(
                context,
              ).textTheme.labelSmall?.copyWith(color: AppTheme.muted(context)),
            ),
          ],
        ),
      ),
    );
  }

  /// _joinInvite joins a community from an invite card. The host (app shell)
  /// may override it to also switch to the joined community; the default is a
  /// plain join (GUI-58).
  Future<void> _joinInvite(String link) async {
    final handler = widget.onJoinInvite;
    if (handler != null) {
      await handler(link);
      return;
    }
    await widget.api.joinLink(link);
  }

  /// _showMessageActions is the touch-platform context menu for a message: a
  /// bottom sheet over the same actions as the hover menu (GUI-31).
  Future<void> _showMessageActions(Message message) async {
    final l = AppLocalizations.of(context);
    final pinned = _isPinned(message.id);
    await showModalBottomSheet<void>(
      context: context,
      builder: (sheetContext) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            // Reaction choices sit at the top of the touch actions sheet (the
            // pointer platforms use the hover header trigger instead).
            if (_canReact)
              Padding(
                padding: const EdgeInsets.fromLTRB(12, 12, 12, 4),
                child: Align(
                  alignment: Alignment.centerLeft,
                  child: Wrap(
                    spacing: 2,
                    runSpacing: 2,
                    children: <Widget>[
                      for (final option in reactionOptions(
                        emojis: message.emojis,
                      ))
                        _reactionChoice(sheetContext, message, option),
                      ReactionCustomButton(
                        api: widget.api,
                        onSelected: (option) {
                          Navigator.of(sheetContext).pop();
                          _addReaction(message, option);
                        },
                      ),
                    ],
                  ),
                ),
              ),
            if (_canSend)
              ListTile(
                leading: const Icon(Icons.format_quote),
                title: Text(l.quoteMessage),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _startQuote(message);
                },
              ),
            if (_canPin)
              ListTile(
                leading: Icon(pinned ? Icons.push_pin_outlined : Icons.push_pin),
                title: Text(pinned ? l.unpinMessage : l.pinMessage),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _togglePin(message);
                },
              ),
          ],
        ),
      ),
    );
  }

  /// _reactionChoice is one tappable reaction in the touch actions sheet; tapping
  /// it closes the sheet and sends the reaction.
  Widget _reactionChoice(
    BuildContext sheetContext,
    Message message,
    ReactionOption option,
  ) {
    return InkWell(
      key: Key('sheet-reaction-${option.key}'),
      borderRadius: BorderRadius.circular(8),
      onTap: () {
        Navigator.of(sheetContext).pop();
        _addReaction(message, option);
      },
      child: Padding(
        padding: const EdgeInsets.all(8),
        child: reactionGlyph(sheetContext, option.key, option.url, 24),
      ),
    );
  }

  /// _buildQuoteBlock draws the NIP-C7 inline quote above a message body: the
  /// quoted author's small avatar and a one-line excerpt of the quoted text,
  /// resolved from the loaded timeline (or the engine lookup). When the quoted
  /// message is unavailable it falls back to a "Quoted message" placeholder.
  /// Tapping it jumps to the quoted message.
  Widget _buildQuoteBlock(AppLocalizations l, Message message) {
    final original = _quoteOriginal(message.quoteId);
    final author = original?.author ?? message.quoteAuthor;
    final content = original?.content ?? '';
    return QuoteBlock(
      key: Key('message-quote-${message.key}'),
      author: author,
      profile: _profiles[author],
      text: content.isEmpty ? l.quotedMessage : _excerpt(content, 160),
      emojis: original?.emojis ?? const <String, String>{},
      onTap: () => _jumpToQuote(message.quoteId),
    );
  }

  /// _buildQuotePreview is the pending-quote strip above the composer: it names
  /// the quoted author, previews the text, and offers to cancel the quote.
  Widget _buildQuotePreview(AppLocalizations l, Message quote) {
    return Container(
      key: const Key('timeline-quote-preview'),
      margin: const EdgeInsets.only(bottom: 8),
      padding: const EdgeInsets.fromLTRB(8, 6, 4, 6),
      decoration: BoxDecoration(
        color: Theme.of(context).colorScheme.surfaceContainer,
        border: Border(
          left: BorderSide(
            color: Theme.of(context).colorScheme.primary,
            width: 3,
          ),
        ),
        // borderRadius: BorderRadius.circular(4),
      ),
      child: Row(
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  _displayName(quote.author),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: Theme.of(context).textTheme.labelSmall?.copyWith(
                    color: Theme.of(context).colorScheme.primary,
                    fontWeight: FontWeight.bold,
                  ),
                ),
                Text(
                  _excerpt(quote.content, 120),
                  maxLines: 2,
                  overflow: TextOverflow.ellipsis,
                  style: Theme.of(context).textTheme.bodySmall?.copyWith(
                    color: AppTheme.muted(context),
                  ),
                ),
              ],
            ),
          ),
          IconButton(
            key: const Key('timeline-quote-cancel'),
            icon: const Icon(Icons.close, size: 18),
            tooltip: l.cancelQuote,
            onPressed: _cancelQuote,
          ),
        ],
      ),
    );
  }

  /// _roleById finds a folded role by its id.
  Role? _roleById(String id) {
    for (final role in _roles) {
      if (role.id == id) return role;
    }
    return null;
  }

  /// _authorColor colors an author name with their most senior server-scope
  /// role (GUI-42), or the muted [RoleColors.roleless] gray when they hold no
  /// role (GUI-52). The community owner uses the theme's grayscale owner
  /// color instead (GUI-60). Role colors are centralized in [RoleColors]. The
  /// key-shape placeholder is always theme-colored, never the role color
  /// (GUI-59).
  Color _authorColor(String pubkey) {
    if (pubkey == widget.community.owner) return AppTheme.owner(context);
    final role = _highestServerRole(pubkey);
    return role == null ? AppTheme.members(context) : RoleColors.role(role);
  }

  /// _highestServerRole returns the author's most senior server-scope role
  /// (smallest position), or null when they hold none.
  Role? _highestServerRole(String pubkey) {
    Role? best;
    for (final id in _memberRoles[pubkey] ?? const <String>[]) {
      final role = _roleById(id);
      if (role == null || !role.scopeServer) continue;
      if (best == null || role.position < best.position) best = role;
    }
    return best;
  }

  /// _formatDay labels a date divider: Today, Yesterday, or an ISO date.
  String _formatDay(AppLocalizations l, DateTime day) {
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day);
    final diff = today.difference(day).inDays;
    if (diff == 0) return l.today;
    if (diff == 1) return l.yesterday;
    final month = day.month.toString().padLeft(2, '0');
    final date = day.day.toString().padLeft(2, '0');
    return '${day.year}-$month-$date';
  }

  /// _buildPinsBar is the pinned-message summary above the timeline; tapping
  /// it opens the pinned list.
  Widget _buildPinsBar(AppLocalizations l) {
    return Material(
      color: Theme.of(context).colorScheme.surfaceContainer,
      child: InkWell(
        key: const Key('timeline-pins'),
        onTap: _openPins,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
          child: Row(
            children: [
              const Icon(Icons.push_pin, size: 16),
              const SizedBox(width: 8),
              Text(l.pinnedCount(_pins.length)),
              const Spacer(),
              const Icon(Icons.chevron_right, size: 18),
            ],
          ),
        ),
      ),
    );
  }

  /// _buildOlderHeader is the top-of-list control for loading older history.
  Widget _buildOlderHeader(AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 8),
      child: Center(
        child: _loadingOlder
            ? LoadingStatus(compact: true, label: l.loadingOlderMessages)
            : TextButton(
                key: const Key('timeline-load-older'),
                onPressed: _loadOlder,
                child: Text(l.loadOlderMessages),
              ),
      ),
    );
  }
}

String _formatTime(DateTime time) {
  final hour = time.hour.toString().padLeft(2, '0');
  final minute = time.minute.toString().padLeft(2, '0');
  return '$hour:$minute';
}

/// _SendMessageIntent is dispatched by the composer's plain-Enter shortcut on
/// Web/desktop (GUI-55).
class _SendMessageIntent extends Intent {
  const _SendMessageIntent();
}

/// _NewForumPostDialog asks for the title and body of a new forum post
/// (CORD-03 §2/§3). The title is required and capped at the protocol's byte
/// limit; it owns its controllers so the route's exit animation never touches
/// a disposed one.
class _NewForumPostDialog extends StatefulWidget {
  const _NewForumPostDialog();

  @override
  State<_NewForumPostDialog> createState() => _NewForumPostDialogState();
}

class _NewForumPostDialogState extends State<_NewForumPostDialog> {
  final TextEditingController _title = TextEditingController();
  final TextEditingController _body = TextEditingController();

  @override
  void initState() {
    super.initState();
    _title.addListener(_onTitleChanged);
  }

  void _onTitleChanged() => setState(() {});

  @override
  void dispose() {
    _title.removeListener(_onTitleChanged);
    _title.dispose();
    _body.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final trimmed = _title.text.trim();
    final tooLong = utf8.encode(trimmed).length > _maxForumTitleBytes;
    final valid = trimmed.isNotEmpty && !tooLong;
    return AlertDialog(
      title: Text(l.newPost),
      content: SizedBox(
        width: 480,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            TextField(
              key: const Key('forum-post-title'),
              controller: _title,
              autofocus: true,
              maxLines: 1,
              textInputAction: TextInputAction.next,
              decoration: InputDecoration(
                labelText: l.postTitleHint,
                errorText: tooLong ? l.postTitleTooLong : null,
              ),
            ),
            const SizedBox(height: 12),
            TextField(
              key: const Key('forum-post-body'),
              controller: _body,
              minLines: 4,
              maxLines: 8,
              decoration: InputDecoration(
                labelText: l.postBodyHint,
                alignLabelWithHint: true,
              ),
            ),
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          key: const Key('forum-post-create'),
          onPressed: valid
              ? () => Navigator.of(
                  context,
                ).pop((title: trimmed, body: _body.text.trim()))
              : null,
          child: Text(l.createPost),
        ),
      ],
    );
  }
}

/// _groupWindowMs is how close (in sender milliseconds) two messages must be to
/// collapse into one author group.
const int _groupWindowMs = 5 * 60 * 1000;

/// _maxForumTitleBytes is CORD-03 §3's subject cap; the New Post dialog rejects
/// a title past it, so the client never emits a post its own reader truncates.
const int _maxForumTitleBytes = 256;

/// _forumEmptyAutoLoadLimit caps how many older pages the forum feed pulls by
/// itself while the loaded window still holds no titled post.
const int _forumEmptyAutoLoadLimit = 3;

/// _threadOpAvatarRadius is the radius of the grouped thread row's root (OP)
/// avatar on its first line; the second line is indented by twice this plus the
/// gap so its icon lines up with the OP content.
const double _threadOpAvatarRadius = 12;

/// _threadCommenterAvatarMax caps how many distinct commenter avatars a grouped
/// thread row shows before collapsing the rest into the summary text.
const int _threadCommenterAvatarMax = 3;

/// _avatarTopInset nudges the message avatar down from the top of the author
/// name so the circle reads as vertically centred on the name rather than
/// floating above it (GUI-59). Tune here; 0 restores the GUI-50 alignment.
const double _avatarTopInset = 2;

/// _TimelineItem is one rendered row: a date divider or a grouped message.
class _TimelineItem {
  _TimelineItem.divider(this.day)
    : message = null,
      showHeader = false,
      keyRotated = false,
      thread = null;

  _TimelineItem.keyRotated()
    : day = null,
      message = null,
      showHeader = false,
      keyRotated = true,
      thread = null;

  _TimelineItem.message(this.message, this.showHeader)
    : day = null,
      keyRotated = false,
      thread = null;

  _TimelineItem.thread(this.thread)
    : day = null,
      message = null,
      showHeader = false,
      keyRotated = false;

  final DateTime? day;
  final Message? message;
  final bool showHeader;
  final bool keyRotated;

  /// thread is set on a grouped thread-reply row (THREADS_TODO §3.3).
  final _ThreadGroup? thread;
}

/// _ThreadGroup is one timeline grouped row: a consecutive run of kind-1111
/// replies to the same root.
class _ThreadGroup {
  const _ThreadGroup({required this.root, required this.replies});

  final String root;
  final List<ThreadReply> replies;
}

/// _TimelineEntry is one item of the merged message/reply stream the layout
/// sorts before grouping.
class _TimelineEntry {
  _TimelineEntry.message(Message this.message) : reply = null;
  _TimelineEntry.reply(ThreadReply this.reply) : message = null;

  final Message? message;
  final ThreadReply? reply;

  int get at => message?.at ?? reply!.at;
  String get id => message?.id ?? reply!.id;
}

/// _QuoteJump is one step of the quote-hop history: the scroll offset and
/// highlight the reader left when tapping an inline quote.
class _QuoteJump {
  const _QuoteJump({required this.offset, required this.highlightId});

  final double offset;
  final String? highlightId;
}
