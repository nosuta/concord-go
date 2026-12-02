import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:image_picker/image_picker.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/timeline_repository.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/blossom_media.dart';
import 'package:concord/features/hex_pattern_placeholder.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/hover_menu.dart';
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

/// ThreadView is one thread's pane: the root message followed by the replies
/// (oldest first) in one scrollable list, and a "reply in thread" composer. The
/// root is not pinned, so the whole thread scrolls together. It is embedded in
/// the content pane the channel chat would occupy (THREADS_TODO §3.2), so it
/// has no [Scaffold]/[AppBar]; the host owns the header and the close
/// affordance.
class ThreadView extends StatefulWidget {
  const ThreadView({
    super.key,
    required this.api,
    required this.community,
    required this.channel,
    required this.root,
    this.isMember,
  });

  final ConcordApi api;
  final Community community;
  final Channel channel;

  /// The thread's root message. Its id is the NIP-22 uppercase E pointer.
  final Message root;

  /// Whether a community id is already joined, forwarded to invite cards.
  final bool Function(String community)? isMember;

  @override
  State<ThreadView> createState() => ThreadViewState();
}

class ThreadViewState extends State<ThreadView> {
  final MentionController _input = MentionController();
  final ScrollController _scroll = ScrollController();
  final FocusNode _inputFocus = FocusNode();
  final ImagePicker _picker = ImagePicker();
  final Set<String> _seen = <String>{};

  // _bottomThreshold is how close (pixels) to the newest reply counts as "at
  // the end" for auto-following a live reply.
  static const double _bottomThreshold = 120;

  List<ThreadReply> _replies = <ThreadReply>[];
  // _reactions holds the NIP-25 tallies for the root and every loaded reply,
  // keyed by their rumor id (the OP's and each comment's pills).
  Map<String, List<Reaction>> _reactions = <String, List<Reaction>>{};

  // Per-channel bits from CORD-04 §8. A null mask (a hand-built Channel) keeps
  // the old permissive behavior.
  bool get _canSend => widget.channel.canInChannel(PermBits.sendMessages);
  bool get _canAttach => widget.channel.canInChannel(PermBits.attachFiles);
  bool get _canReact => widget.channel.canInChannel(PermBits.addReactions);
  // _quote is the pending NIP-C7 inline quote for the composer, or null.
  _QuoteTarget? _quote;
  // _pendingMedia are attachments uploaded (to Blossom) and ready to send with
  // the next reply. _uploading gates the attach button while a pick is in
  // flight, matching the chat composer.
  final List<MediaAttachment> _pendingMedia = <MediaAttachment>[];
  bool _uploading = false;
  // _reactionsTimer debounces reaction-event bursts into one tallies refetch.
  Timer? _reactionsTimer;
  // _quotes resolves NIP-C7 quote targets (root or reply q tags) that are not
  // loaded here via the engine lookup (null = not found). _quotesRequested
  // dedupes the lookups.
  final Map<String, Message?> _quotes = <String, Message?>{};
  final Set<String> _quotesRequested = <String>{};
  // _repo is the channel's shared timeline read model. Profiles live there, not
  // in this view: the chat has usually resolved the OP and reply authors
  // already, so reusing its map paints their names/avatars on the first frame
  // instead of after a second kind-0 round-trip (perf).
  late final TimelineRepository _repo;
  // _lastProfiles is the shared profile map the last paint used, so a
  // repository notification that did not touch profiles does not rebuild.
  Map<String, Profile> _lastProfiles = const <String, Profile>{};
  // _profiles is the channel's resolved kind-0 metadata, owned by the shared
  // timeline repository (the chat and this thread read the same map).
  Map<String, Profile> get _profiles =>
      _repo.state(widget.community.id, widget.channel.id)?.profiles ??
      const <String, Profile>{};
  List<Role> _roles = const <Role>[];
  final Map<String, List<String>> _memberRoles = <String, List<String>>{};
  bool _loading = true;
  // _refreshing guards a silent reply refresh so overlapping catch-up events
  // coalesce into one reload. _reloadPending remembers a catch-up that stored
  // replies while a page load was already in flight, so the page re-reads once
  // that load settles instead of dropping the event.
  bool _refreshing = false;
  bool _reloadPending = false;
  bool _sending = false;
  bool _hasInput = false;
  bool _hasMore = false;
  bool _loadingOlder = false;
  String? _error;
  StreamSubscription<Event>? _events;

  @override
  void initState() {
    super.initState();
    _repo = ConcordData.of(widget.api).timelines;
    _repo.addListener(_onProfilesChanged);
    _lastProfiles = _profiles;
    // Resolve the OP's kind-0 metadata in parallel with the replies page. The
    // shared repository usually holds it already (the chat loaded this
    // channel), in which case this is a no-op and the header paints with a name
    // and avatar on the first frame.
    unawaited(_loadProfiles(<String>[widget.root.author]));
    _load();
    _scroll.addListener(_onScroll);
    _input.addListener(_onInputChanged);
    _events = widget.api
        .subscribe(community: widget.community.id)
        .listen(_onEvent, onError: (_) {});
  }

  @override
  void dispose() {
    _repo.removeListener(_onProfilesChanged);
    _events?.cancel();
    _reactionsTimer?.cancel();
    _input.removeListener(_onInputChanged);
    _input.dispose();
    _inputFocus.dispose();
    _scroll.dispose();
    super.dispose();
  }

  /// _onProfilesChanged repaints when the shared profile map gained an author
  /// (the OP, a reply author, or a background kind-0 refresh). Other repository
  /// updates (messages, reactions) leave the map identical, so the thread does
  /// not rebuild for the channel's traffic.
  void _onProfilesChanged() {
    final profiles = _profiles;
    if (identical(profiles, _lastProfiles)) return;
    _lastProfiles = profiles;
    if (mounted) setState(() {});
  }

  void _onInputChanged() {
    final hasInput = _input.hasContent;
    if (hasInput != _hasInput) setState(() => _hasInput = hasInput);
  }

  void _onEvent(Event event) {
    switch (event.whichEvent()) {
      case Event_Event.threadReply:
        final event2 = event.threadReply;
        if (event2.channel != widget.channel.id) return;
        final reply = ThreadReply.fromEvent(event2);
        if (reply.root != widget.root.id) return;
        if (!_seen.add(reply.key)) return;
        final next = <ThreadReply>[..._replies, reply]..sort(_compareReplies);
        setState(() => _replies = next);
        _loadProfiles(<String>[reply.author]);
        _ensureMemberRoles(<String>[reply.author]);
        _ensureQuotes(<String>[reply.quoteId]);
        _scrollToBottomIfAtEnd();
        _markThreadRead();
      case Event_Event.reaction:
        // A live reaction changes a target's pills; refetch the tallies (the
        // engine owns the dedupe/latest-wins logic), like the chat timeline.
        if (event.reaction.channel != widget.channel.id) return;
        _scheduleReactionsReload();
      case Event_Event.sync:
        // A channel catch-up (or full sync) may have stored replies or
        // reactions the thread had not seen. The catch-up now runs behind the
        // store-first reply page (like History), so this is what fills a cold
        // thread in; a pass that stored nothing leaves the page alone.
        if (event.sync.community != widget.community.id) return;
        if (event.sync.channel.isEmpty ||
            event.sync.channel == widget.channel.id) {
          if (event.sync.stored > 0) unawaited(_load(silent: true));
          _loadReactions();
        }
      case Event_Event.profiles:
        // The engine refreshed kind-0 metadata in the background; re-resolve
        // the authors this channel/thread already shows so their names,
        // avatars and quote blocks repaint.
        _repo.refreshProfiles(
          widget.community.id,
          widget.channel.id,
          event.profiles.pubkeys,
        );
      case Event_Event.ready:
        if (event.ready.community != widget.community.id) return;
        _loadReactions();
      default:
        return;
    }
  }

  /// _scheduleReactionsReload coalesces a burst of reaction events into one
  /// tallies refetch.
  void _scheduleReactionsReload() {
    _reactionsTimer?.cancel();
    _reactionsTimer = Timer(const Duration(milliseconds: 200), () {
      if (mounted) _loadReactions();
    });
  }

  static int _compareReplies(ThreadReply a, ThreadReply b) {
    if (a.at != b.at) return a.at.compareTo(b.at);
    return a.id.compareTo(b.id);
  }

  /// _scrollToBottomIfAtEnd follows a new reply only when the reader was
  /// already at the newest one. A reply arriving while they are reading older
  /// comments must not move their viewport.
  void _scrollToBottomIfAtEnd() {
    if (!_scroll.hasClients) return;
    if (_scroll.position.maxScrollExtent - _scroll.position.pixels >
        _bottomThreshold) {
      return;
    }
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_scroll.hasClients) return;
      _scroll.jumpTo(_scroll.position.maxScrollExtent);
    });
  }

  /// _load reads the thread's replies page. [silent] reloads behind an already
  /// painted thread (a catch-up stored new replies): it keeps the current rows
  /// and scroll position, coalesces overlapping refreshes, and never replaces a
  /// loaded thread with an error.
  Future<void> _load({bool silent = false}) async {
    if (silent) {
      if (_refreshing || _loading) {
        _reloadPending = true;
        return;
      }
      _refreshing = true;
    } else {
      setState(() {
        _loading = true;
        _error = null;
      });
    }
    try {
      final page = await widget.api.threadReplies(
        community: widget.community.id,
        channel: widget.channel.id,
        root: widget.root.id,
      );
      if (!mounted) return;
      final merged = <String, ThreadReply>{
        for (final reply in page.replies) reply.key: reply,
        for (final reply in _replies) reply.key: reply,
      }.values.toList()..sort(_compareReplies);
      setState(() {
        _replies = merged;
        // A silent reload must not disturb paging: the reader may already be
        // several pages back, and page one's "more" says nothing about that.
        _hasMore = silent ? _hasMore : page.more;
        _seen
          ..clear()
          ..addAll(merged.map((reply) => reply.key));
        _loading = false;
      });
      _loadProfiles(<String>[
        widget.root.author,
        ...page.replies.map((reply) => reply.author),
      ]);
      // The OP's name is coloured from its roles too, so include the root
      // author here — loading roles only for replies leaves it permanently
      // roleless.
      _ensureMemberRoles(<String>[
        widget.root.author,
        ...merged.map((reply) => reply.author),
      ]);
      _ensureQuotes(<String>[
        widget.root.quoteId,
        ...merged.map((reply) => reply.quoteId),
      ]);
      _loadReactions();
      _markThreadRead();
    } catch (error) {
      if (!mounted) return;
      // A background refresh must not replace a loaded thread with an error.
      if (silent) return;
      setState(() {
        _error = '$error';
        _loading = false;
      });
    } finally {
      if (silent) _refreshing = false;
      if (_reloadPending) {
        // A catch-up stored replies while this load was in flight; re-read now
        // that it settled so the page does not keep showing the pre-sync store.
        _reloadPending = false;
        unawaited(_load(silent: true));
      }
    }
  }

  /// _loadOlder prepends the previous page of replies.
  Future<void> _loadOlder() async {
    if (_loadingOlder || !_hasMore || _replies.isEmpty) return;
    setState(() => _loadingOlder = true);
    try {
      final page = await widget.api.threadReplies(
        community: widget.community.id,
        channel: widget.channel.id,
        root: widget.root.id,
        before: _replies.first,
      );
      if (!mounted) return;
      final fresh = page.replies
          .where((reply) => !_seen.contains(reply.key))
          .toList();
      _seen.addAll(fresh.map((reply) => reply.key));
      setState(() {
        _replies = <ThreadReply>[...fresh, ..._replies];
        _hasMore = page.more;
        _loadingOlder = false;
      });
      _loadProfiles(fresh.map((reply) => reply.author));
      // The prepended replies may carry their own reaction tallies.
      if (fresh.isNotEmpty) _loadReactions();
    } catch (_) {
      if (mounted) setState(() => _loadingOlder = false);
    }
  }

  /// _loadReactions fetches the NIP-25 tallies for the root and every loaded
  /// reply (the OP's and each comment's pills).
  Future<void> _loadReactions() async {
    final targets = <String>[
      widget.root.id,
      for (final reply in _replies)
        if (reply.id.isNotEmpty) reply.id,
    ];
    try {
      final fetched = await widget.api.reactionSummaries(
        community: widget.community.id,
        channel: widget.channel.id,
        targets: targets,
      );
      if (!mounted) return;
      setState(() => _reactions = fetched);
    } catch (_) {
      // Reaction pills are advisory.
    }
  }

  /// _showReactors lists the accounts that reacted with [reaction]. The pill is
  /// the list's trigger; retracting our own reaction lives inside the sheet.
  Future<void> _showReactors(Reaction reaction) async {
    await _loadProfiles(reaction.reactors);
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

  /// _addReaction sends a freshly picked reaction to [targetId].
  Future<void> _addReaction(
    String targetId,
    String targetAuthor,
    ReactionOption option,
  ) async {
    if (!_canReact) return;
    try {
      await widget.api.sendReaction(
        community: widget.community.id,
        channel: widget.channel.id,
        target: targetId,
        targetAuthor: targetAuthor,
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

  /// _startQuote arms the composer to inline-quote [target] (NIP-C7).
  void _startQuote(_QuoteTarget target) {
    if (!_canSend) return;
    setState(() => _quote = target);
  }

  /// _cancelQuote drops the pending quote so the next reply is plain.
  void _cancelQuote() {
    if (_quote == null) return;
    setState(() => _quote = null);
  }

  /// _toggleSubscription follows or unfollows this thread. Following also shows
  /// it in the channel list; unfollowing removes it.
  Future<void> _toggleSubscription() async {
    final api = widget.api;
    final subscribed = api.isThreadSubscribed(
      widget.community.id,
      widget.channel.id,
      widget.root.id,
    );
    try {
      if (subscribed) {
        await api.unsubscribeThread(
          community: widget.community.id,
          channel: widget.channel.id,
          root: widget.root.id,
        );
      } else {
        await _subscribeThread(readAt: _newestReplyAt());
      }
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.subscribe, '$error'))),
      );
      return;
    }
    if (mounted) setState(() {});
  }

  /// _subscribeThread follows this thread with the given read marker. Used by the
  /// subscribe button and by sending a reply (auto-subscribe).
  Future<void> _subscribeThread({required int readAt}) {
    return widget.api.subscribeThread(
      ThreadSubscription(
        community: widget.community.id,
        channel: widget.channel.id,
        root: widget.root.id,
        rootAuthor: widget.root.author,
        title: _subscriptionTitle(),
        rootAt: widget.root.at,
        readAt: readAt,
      ),
    );
  }

  /// _subscriptionTitle is the root content stored with a followed thread, so the
  /// channel list can render a title and reopen the thread without loading the
  /// root first. Whitespace is collapsed to keep it one line.
  String _subscriptionTitle() {
    final source = widget.root.subject.isNotEmpty
        ? widget.root.subject
        : widget.root.content;
    return source.replaceAll(RegExp(r'\s+'), ' ').trim();
  }

  /// _newestReplyAt is the newest loaded reply's timestamp, 0 when none.
  int _newestReplyAt() {
    var at = 0;
    for (final reply in _replies) {
      if (reply.at > at) at = reply.at;
    }
    return at;
  }

  /// _markThreadRead advances the followed thread's read marker to the newest
  /// loaded reply, so opening/reading it clears the channel-list unread badge.
  Future<void> _markThreadRead() async {
    final at = _newestReplyAt();
    if (at <= 0) return;
    await widget.api.setThreadReadMarker(
      community: widget.community.id,
      channel: widget.channel.id,
      root: widget.root.id,
      at: at,
    );
  }

  void _onScroll() {
    if (!_scroll.hasClients) return;
    if (_scroll.position.pixels <= 120) _loadOlder();
  }

  /// _loadProfiles resolves names/avatars through the shared timeline
  /// repository, so a profile the chat already resolved is reused here instead
  /// of fetched again. The repository dedupes authors it already asked for.
  Future<void> _loadProfiles(Iterable<String> authors) {
    return _repo.ensureProfiles(
      widget.community.id,
      widget.channel.id,
      authors,
    );
  }

  Future<void> _ensureMemberRoles(Iterable<String> authors) async {
    final missing = authors
        .where((a) => a.isNotEmpty && !_memberRoles.containsKey(a))
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    if (_roles.isEmpty) {
      try {
        final roles = await widget.api.roles(widget.community.id);
        if (mounted) setState(() => _roles = roles);
      } catch (_) {}
    }
    try {
      final members = await widget.api.listMembers(
        widget.community.id,
        pubkeys: missing,
      );
      if (!mounted) return;
      setState(() {
        for (final member in members) {
          _memberRoles[member.pubkey] = member.roleIds;
        }
        for (final a in missing) {
          _memberRoles.putIfAbsent(a, () => const <String>[]);
        }
      });
    } catch (_) {}
  }

  String _displayName(String pubkey) {
    final label = _profiles[pubkey]?.label ?? '';
    return label.isNotEmpty ? label : shortNpub(pubkey);
  }

  /// _openProfile is every thread author entry point (avatar, author name, and
  /// tapped `@mention`): the same member sheet the member list uses.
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

  /// _ensureQuotes resolves NIP-C7 quote targets carried by the root or the
  /// replies (kind 1111 can quote too), so the quote block shows the quoted
  /// excerpt even though the target lives in the channel timeline, not here.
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
        if (message != null) _loadProfiles(<String>[message.author]);
      } catch (_) {
        // Leave unresolved; the block falls back to the q tag's author.
      }
    }
  }

  /// _excerpt collapses text to a single-line preview of at most [max]
  /// characters, for a quote block.
  String _excerpt(String text, int max) {
    final collapsed = text.replaceAll(RegExp(r'\s+'), ' ').trim();
    if (collapsed.length <= max) return collapsed;
    return '${collapsed.substring(0, max)}…';
  }

  /// _buildQuote renders a root or reply's NIP-C7 inline quote, if it has one.
  Widget _buildQuote(
    AppLocalizations l, {
    required String quoteId,
    required String quoteAuthor,
    required String rowKey,
  }) {
    final original = _quotes[quoteId];
    final author = original?.author ?? quoteAuthor;
    final content = original?.content ?? '';
    return QuoteBlock(
      key: Key('thread-quote-$rowKey'),
      author: author,
      profile: _profiles[author],
      text: content.isEmpty ? l.quotedMessage : _excerpt(content, 160),
      emojis: original?.emojis ?? const <String, String>{},
    );
  }

  Color _authorColor(String pubkey) {
    if (pubkey == widget.community.owner) return AppTheme.owner(context);
    Role? best;
    for (final id in _memberRoles[pubkey] ?? const <String>[]) {
      for (final role in _roles) {
        if (role.id == id && role.scopeServer) {
          if (best == null || role.position < best.position) best = role;
        }
      }
    }
    return best == null ? AppTheme.members(context) : RoleColors.role(best);
  }

  /// _insertEmoji places a custom emoji's `:shortcode:` token at the caret and
  /// returns focus to the reply field.
  void _insertEmoji(String shortcode) {
    if (!mounted) return;
    _input.insertText(':$shortcode:');
    _inputFocus.requestFocus();
  }

  Future<void> _send() async {
    if (!_canSend) return;
    final text = _input.wireContent.trim();
    if (_sending || (text.isEmpty && _pendingMedia.isEmpty)) return;
    final quote = _quote;
    final media = List<MediaAttachment>.of(_pendingMedia);
    setState(() => _sending = true);
    try {
      final emojis = await widget.api.usedEmojiFavorites(text);
      final reply = await widget.api.sendThreadReply(
        community: widget.community.id,
        channel: widget.channel.id,
        root: widget.root.id,
        parent: widget.root.id,
        rootAuthor: widget.root.author,
        parentAuthor: widget.root.author,
        text: text,
        quoteId: quote?.id ?? '',
        quoteAuthor: quote?.author ?? '',
        media: media,
        emojis: emojis,
      );
      _input.clear();
      if (mounted) {
        setState(() {
          _pendingMedia.clear();
          if (quote != null) _quote = null;
        });
      }
      // Commenting follows the thread (auto-subscribe), so it appears under the
      // channel in the list; the new reply also clears its unread badge.
      try {
        await _subscribeThread(readAt: reply.at);
      } catch (_) {
        // A failed follow is not a failed send; the button retries it.
      }
      // Touch platforms drop focus so the keyboard does not cover the reply.
      dismissKeyboardAfterSend();
      if (_seen.add(reply.key)) {
        final next = <ThreadReply>[..._replies, reply]..sort(_compareReplies);
        setState(() => _replies = next);
        _scrollToBottomIfAtEnd();
      }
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
  /// (encrypted), and queues the resulting attachment for the next reply. It
  /// mirrors the chat composer so a thread reply can carry media too.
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

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return Column(
      key: const Key('thread-view'),
      children: [
        Expanded(child: _buildReplies(l)),
        if (_canSend) _buildComposer(l) else _buildReadOnlyNotice(l),
      ],
    );
  }

  /// _buildReadOnlyNotice replaces the reply composer when SEND_MESSAGES is
  /// absent in the Channel (CORD-04 §8).
  Widget _buildReadOnlyNotice(AppLocalizations l) {
    return ColoredBox(
      key: const Key('thread-read-only'),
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

  Widget _buildRootHeader(AppLocalizations l) {
    final root = widget.root;
    final deleted = root.content.isEmpty && root.author.isEmpty;
    final theme = Theme.of(context);
    final subscribed = widget.api.isThreadSubscribed(
      widget.community.id,
      widget.channel.id,
      root.id,
    );
    return Padding(
      key: const Key('thread-root'),
      padding: const EdgeInsets.fromLTRB(12, 12, 12, 12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              InkWell(
                customBorder: const CircleBorder(),
                onTap: () => _openProfile(root.author),
                child: UserAvatar(
                  pubkey: root.author,
                  profile: _profiles[root.author],
                  radius: 20,
                ),
              ),
              const SizedBox(width: 8),
              // Two lines to the right of the avatar: the author's name, then
              // the deterministic key shape plus the npub's short form.
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    InkWell(
                      onTap: () => _openProfile(root.author),
                      child: Text(
                        _displayName(root.author),
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelLarge?.copyWith(
                          fontSize: 16,
                          color: _authorColor(root.author),
                          fontWeight: FontWeight.bold,
                        ),
                      ),
                    ),
                    const SizedBox(height: 3),
                    Row(
                      children: [
                        HexPatternPlaceholder(seed: root.author, size: 16),
                        const SizedBox(width: 6),
                        Text(
                          shortNpub(root.author),
                          style: theme.textTheme.bodySmall?.copyWith(
                            color: AppTheme.muted(context),
                          ),
                        ),
                      ],
                    ),
                  ],
                ),
              ),
              const SizedBox(width: 8),
              // Follow/unfollow the thread. The affordance sits at the OP's
              // top-right; following shows it under the channel in the list.
              OutlinedButton.icon(
                key: const Key('thread-subscribe'),
                onPressed: _toggleSubscription,
                icon: Icon(
                  subscribed
                      ? Icons.notifications_active
                      : Icons.notifications_none,
                  size: 16,
                ),
                label: Text(subscribed ? l.subscribed : l.subscribe),
                style: OutlinedButton.styleFrom(
                  visualDensity: VisualDensity.compact,
                  padding: const EdgeInsets.symmetric(horizontal: 12),
                  textStyle: theme.textTheme.labelMedium,
                ),
              ),
            ],
          ),
          const SizedBox(height: 10),
          // The body is not indented under the avatar; it spans the full width
          // and reads a little larger, like a detail view.
          if (deleted)
            Text(
              l.threadRootDeleted,
              style: TextStyle(
                fontStyle: FontStyle.italic,
                color: AppTheme.muted(context),
              ),
            )
          else ...[
            if (root.subject.isNotEmpty)
              Padding(
                key: Key('thread-subject-${root.key}'),
                padding: const EdgeInsets.only(bottom: 6),
                child: Text(
                  root.subject,
                  style: theme.textTheme.titleLarge?.copyWith(
                    fontWeight: FontWeight.bold,
                  ),
                ),
              ),
            if (root.quoteId.isNotEmpty)
              _buildQuote(
                l,
                quoteId: root.quoteId,
                quoteAuthor: root.quoteAuthor,
                rowKey: root.key,
              ),
            MessageBody(
              content: root.content,
              api: widget.api,
              emojis: root.emojis,
              attachments: root.media,
              roleMentions: root.roleMentions,
              style: theme.textTheme.bodyLarge?.copyWith(fontSize: 18),
              onResolveReference: widget.api.resolveReference,
              onResolveMention: (pubkey) => widget.api.mentionLabel(
                pubkey,
                community: widget.community.id,
              ),
              onOpenMention: _openProfile,
            ),
          ],
          const SizedBox(height: 10),
          // Date and comment count, then the reaction pills (omitted when the
          // OP has no reactions).
          Row(
            children: [
              Text(
                _formatDateTime(context, root.time),
                style: theme.textTheme.labelSmall?.copyWith(
                  color: AppTheme.muted(context),
                ),
              ),
              const SizedBox(width: 12),
              Text(
                l.threadCommentCount(_replies.length),
                style: theme.textTheme.labelSmall?.copyWith(
                  color: AppTheme.muted(context),
                ),
              ),
            ],
          ),
          ReactionBar(
            reactions: _reactions[root.id] ?? const <Reaction>[],
            onShowReactors: (reaction) => _showReactors(reaction),
          ),
        ],
      ),
    );
  }

  Widget _buildReplies(AppLocalizations l) {
    // The root message is the first item of the same scrollable list as the
    // replies, so the whole thread scrolls together (the root is not pinned).
    if (_loading) {
      return ListView(
        controller: _scroll,
        padding: const EdgeInsets.symmetric(vertical: 8),
        children: [
          _buildRootHeader(l),
          const SizedBox(height: 24),
          LoadingStatus(label: l.loadingThread),
        ],
      );
    }
    if (_error != null) {
      return ListView(
        controller: _scroll,
        padding: const EdgeInsets.symmetric(vertical: 8),
        children: [
          _buildRootHeader(l),
          Padding(
            padding: const EdgeInsets.all(24),
            child: Text(_error!, textAlign: TextAlign.center),
          ),
        ],
      );
    }
    final showOlder = _hasMore || _loadingOlder;
    // Index layout: [root] [older?] [replies... | no-replies].
    final leading = 1 + (showOlder ? 1 : 0);
    final trailing = _replies.isEmpty ? 1 : _replies.length;
    return ListView.builder(
      controller: _scroll,
      padding: const EdgeInsets.symmetric(vertical: 8),
      itemCount: leading + trailing,
      itemBuilder: (context, index) {
        if (index == 0) {
          return Column(
            mainAxisSize: MainAxisSize.min,
            children: [_buildRootHeader(l), const Divider(height: 1)],
          );
        }
        if (showOlder && index == 1) {
          return Padding(
            padding: const EdgeInsets.symmetric(vertical: 8),
            child: Center(
              child: _loadingOlder
                  ? LoadingStatus(
                      compact: true,
                      label: l.loadingOlderMessages,
                    )
                  : TextButton(
                      key: const Key('thread-load-older'),
                      onPressed: _loadOlder,
                      child: Text(l.loadOlderMessages),
                    ),
            ),
          );
        }
        if (_replies.isEmpty) {
          return Padding(
            padding: const EdgeInsets.all(24),
            child: Center(child: Text(l.noReplies)),
          );
        }
        return _buildReplyRow(l, _replies[index - leading]);
      },
    );
  }

  Widget _buildReplyRow(AppLocalizations l, ThreadReply reply) {
    final nested = reply.parent.isNotEmpty && reply.parent != reply.root;
    final hoverMenus = revealMenusOnHover();
    return HoverBuilder(
      // The Material/InkWell wraps the whole row so a pointer hover tints the
      // comment like the chat timeline; the floating toolbar stays lit while
      // the pointer is over it.
      builder: (context, hovering) => Material(
        type: MaterialType.transparency,
        child: InkWell(
          // Keep the InkWell enabled so the hover highlight paints; on a
          // pointer platform a click does nothing (the toolbar offers the
          // actions), on touch tap/long-press open the actions sheet.
          onTap: hoverMenus ? () {} : () => _showReplyActions(reply),
          onLongPress: hoverMenus ? null : () => _showReplyActions(reply),
          child: Stack(
            children: [
              Padding(
                key: Key('thread-reply-${reply.key}'),
                padding: const EdgeInsets.fromLTRB(12, 6, 12, 6),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    InkWell(
                      customBorder: const CircleBorder(),
                      onTap: () => _openProfile(reply.author),
                      child: UserAvatar(
                        pubkey: reply.author,
                        profile: _profiles[reply.author],
                        radius: 18,
                      ),
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Row(
                            children: [
                              Flexible(
                                child: InkWell(
                                  onTap: () => _openProfile(reply.author),
                                  child: Text(
                                    _displayName(reply.author),
                                    overflow: TextOverflow.ellipsis,
                                    style: Theme.of(context)
                                        .textTheme
                                        .labelLarge
                                        ?.copyWith(
                                          fontSize: 14,
                                          color: _authorColor(reply.author),
                                          fontWeight: FontWeight.bold,
                                        ),
                                  ),
                                ),
                              ),
                              const SizedBox(width: 8),
                              Text(
                                _formatTime(reply.time),
                                style: Theme.of(context).textTheme.labelSmall
                                    ?.copyWith(color: AppTheme.muted(context)),
                              ),
                            ],
                          ),
                          if (nested)
                            Padding(
                              padding: const EdgeInsets.only(top: 2),
                              child: Text(
                                '→ @${_displayName(reply.parentAuthor)}',
                                style: Theme.of(context).textTheme.labelSmall
                                    ?.copyWith(color: AppTheme.muted(context)),
                              ),
                            ),
                          if (reply.quoteId.isNotEmpty)
                            _buildQuote(
                              l,
                              quoteId: reply.quoteId,
                              quoteAuthor: reply.quoteAuthor,
                              rowKey: reply.key,
                            ),
                          MessageBody(
                            content: reply.content,
                            api: widget.api,
                            emojis: reply.emojis,
                            attachments: reply.media,
                            onResolveReference: widget.api.resolveReference,
                            onResolveMention: (pubkey) =>
                                widget.api.mentionLabel(
                                  pubkey,
                                  community: widget.community.id,
                                ),
                            onOpenMention: _openProfile,
                          ),
                          ReactionBar(
                            reactions:
                                _reactions[reply.id] ?? const <Reaction>[],
                            onShowReactors: (reaction) =>
                                _showReactors(reaction),
                          ),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
              if (hoverMenus)
                Positioned(
                  top: 2,
                  right: 20,
                  child: HoverReveal(
                    visible: hovering,
                    child: _buildReplyHoverActions(l, reply),
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }

  /// _buildReplyHoverActions is a comment's floating toolbar — add reaction and
  /// quote — revealed at the row's right edge on hover (GUI-31).
  Widget _buildReplyHoverActions(AppLocalizations l, ThreadReply reply) {
    return Material(
      color: Theme.of(context).colorScheme.surface,
      borderRadius: BorderRadius.circular(8),
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 2),
        child: SizedBox(
          height: 22,
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (_canReact)
                ReactionAddButton(
                  options: reactionOptions(emojis: reply.emojis),
                  api: widget.api,
                  onSelected: (option) =>
                      _addReaction(reply.id, reply.author, option),
                ),
              const SizedBox(width: 4),
              if (_canSend)
                IconButton(
                  key: Key('thread-reply-quote-${reply.key}'),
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
                  onPressed: () => _startQuote(_quoteTargetFor(reply)),
                ),
            ],
          ),
        ),
      ),
    );
  }

  /// _showReplyActions is a comment's touch-platform context menu: reaction
  /// choices and quote, mirroring the chat timeline's actions sheet.
  Future<void> _showReplyActions(ThreadReply reply) async {
    final l = AppLocalizations.of(context);
    await showModalBottomSheet<void>(
      context: context,
      builder: (sheetContext) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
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
                        emojis: reply.emojis,
                      ))
                        IconButton(
                          onPressed: () {
                            Navigator.of(sheetContext).pop();
                            _addReaction(reply.id, reply.author, option);
                          },
                          icon: reactionGlyph(
                            sheetContext,
                            option.key,
                            option.url,
                            20,
                          ),
                        ),
                      ReactionCustomButton(
                        api: widget.api,
                        onSelected: (option) {
                          Navigator.of(sheetContext).pop();
                          _addReaction(reply.id, reply.author, option);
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
                _startQuote(_quoteTargetFor(reply));
              },
            ),
          ],
        ),
      ),
    );
  }

  /// _quoteTargetFor builds the composer's pending quote from a comment.
  _QuoteTarget _quoteTargetFor(ThreadReply reply) => _QuoteTarget(
    id: reply.id,
    author: reply.author,
    content: reply.content,
    emojis: reply.emojis,
  );

  /// _buildComposer is the thread reply bar. It mirrors the chat composer
  /// (GUI-55): chrome-free, surface background that takes the message hover
  /// tint while focused, a faint hint, image attachments, and the same
  /// platform-specific send affordance (Enter sends on web/desktop; touch
  /// reveals the button while the field or an attachment is non-empty).
  Widget _buildComposer(AppLocalizations l) {
    final theme = Theme.of(context);
    final keyboard = isPointerKeyboardPlatform();
    final field = MentionField(
      fieldKey: const Key('thread-input'),
      controller: _input,
      focusNode: _inputFocus,
      api: widget.api,
      community: widget.community.id,
      minLines: 1,
      maxLines: keyboard ? null : 5,
      keyboardType: TextInputType.multiline,
      textInputAction: TextInputAction.newline,
      decoration: InputDecoration(
        hintText: l.threadReplyHint,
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
    // The bar carries the whole field's background, like the chat composer:
    // surface at rest, the same tint a hovered chat message gets while typing.
    return ListenableBuilder(
      listenable: _inputFocus,
      builder: (context, _) => ColoredBox(
        key: const Key('thread-composer'),
        color: _inputFocus.hasFocus
            ? theme.hoverColor
            : theme.colorScheme.surface,
        child: SafeArea(
          top: false,
          child: Padding(
            padding: const EdgeInsets.all(8),
            // Same tap region as the chat composer: controls next to the
            // field must not count as outside taps and drop focus.
            child: KeyboardDismissOnTapOutside(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  if (_quote != null) _buildQuotePreview(l, _quote!),
                  if (_pendingMedia.isNotEmpty) _buildPendingMedia(l),
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.end,
                    children: [
                      EmojiPickerButton(
                        api: widget.api,
                        buttonKey: const Key('thread-emoji'),
                        onSelected: _insertEmoji,
                      ),
                      if (_canAttach)
                        IconButton(
                          key: const Key('thread-attach'),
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
                        child: keyboard
                            ? Shortcuts(
                                shortcuts: const <ShortcutActivator, Intent>{
                                  SingleActivator(LogicalKeyboardKey.enter):
                                      _SendThreadIntent(),
                                },
                                child: Actions(
                                  actions: <Type, Action<Intent>>{
                                    _SendThreadIntent:
                                        CallbackAction<_SendThreadIntent>(
                                          onInvoke: (_) {
                                            _send();
                                            return null;
                                          },
                                        ),
                                  },
                                  child: field,
                                ),
                              )
                            : field,
                      ),
                      AnimatedSwitcher(
                        duration: const Duration(milliseconds: 150),
                        transitionBuilder: (child, animation) =>
                            ScaleTransition(scale: animation, child: child),
                        child:
                            !keyboard && (_hasInput || _pendingMedia.isNotEmpty)
                            ? Padding(
                                key: const ValueKey<String>(
                                  'thread-send-visible',
                                ),
                                padding: const EdgeInsets.only(left: 8),
                                child: IconButton.filled(
                                  key: const Key('thread-send'),
                                  style: AppTheme.filledControlStyle(context),
                                  onPressed: _sending ? null : _send,
                                  icon: const Icon(Icons.send),
                                ),
                              )
                            : const SizedBox.shrink(),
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

  /// _buildPendingMedia shows the attachments queued for the next reply, each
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
                key: Key('thread-attachment-$i'),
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

  /// _buildQuotePreview is the pending-quote strip above the composer: it names
  /// the quoted author, previews the text, and offers to cancel the quote.
  Widget _buildQuotePreview(AppLocalizations l, _QuoteTarget quote) {
    return Container(
      key: const Key('thread-quote-preview'),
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
            key: const Key('thread-quote-cancel'),
            icon: const Icon(Icons.close, size: 18),
            tooltip: l.cancelQuote,
            onPressed: _cancelQuote,
          ),
        ],
      ),
    );
  }
}

/// _QuoteTarget is the composer's pending NIP-C7 inline quote: the id and author
/// of the quoted rumor plus a preview of its text and emojis.
class _QuoteTarget {
  const _QuoteTarget({
    required this.id,
    required this.author,
    required this.content,
    required this.emojis,
  });

  final String id;
  final String author;
  final String content;
  final Map<String, String> emojis;
}

class _SendThreadIntent extends Intent {
  const _SendThreadIntent();
}

String _formatTime(DateTime time) {
  final hour = time.hour.toString().padLeft(2, '0');
  final minute = time.minute.toString().padLeft(2, '0');
  return '$hour:$minute';
}

/// _formatDateTime renders a full, locale-aware date and time for the thread
/// OP's meta line.
String _formatDateTime(BuildContext context, DateTime time) {
  final local = MaterialLocalizations.of(context);
  final date = local.formatMediumDate(time);
  final clock = local.formatTimeOfDay(TimeOfDay.fromDateTime(time));
  return '$date $clock';
}
