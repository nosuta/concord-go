import 'dart:async';

import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/member_sheet.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/pb/event.pb.dart';

/// AllMessagesView is the merged "All messages" feed (GUI-20): the newest
/// messages from every channel of a community in one read-only timeline. It
/// has no input bar (a message needs one channel), so selecting a row's channel
/// is how the user replies. Newest messages are fetched once and kept fresh by
/// the live event stream, mirroring [TimelineView].
class AllMessagesView extends StatefulWidget {
  const AllMessagesView({
    super.key,
    required this.api,
    required this.community,
    this.channelNames = const <String, String>{},
  });

  final ConcordApi api;
  final Community community;

  /// channelNames maps a channel id to its folded display name, for the row
  /// tag. Ids missing here fall back to a shortened id.
  final Map<String, String> channelNames;

  @override
  State<AllMessagesView> createState() => AllMessagesViewState();
}

class AllMessagesViewState extends State<AllMessagesView> {
  static const int _limit = 50;

  final ScrollController _scroll = ScrollController();
  final Set<String> _seen = <String>{};

  List<Message> _messages = <Message>[];
  Map<String, Profile> _profiles = <String, Profile>{};
  final Set<String> _profilesRequested = <String>{};
  bool _loading = true;
  String? _error;
  StreamSubscription<Event>? _events;
  Timer? _reloadTimer;

  @override
  void initState() {
    super.initState();
    _load();
    _events = widget.api
        .subscribe(community: widget.community.id)
        .listen(
          _onEvent,
          onError: (Object error) {
            if (!mounted) return;
            setState(
              () => _error = AppLocalizations.of(
                context,
              ).eventStreamError('$error'),
            );
          },
        );
  }

  @override
  void dispose() {
    _events?.cancel();
    _reloadTimer?.cancel();
    _scroll.dispose();
    super.dispose();
  }

  void _onEvent(Event event) {
    switch (event.whichEvent()) {
      case Event_Event.message:
        final message = Message.fromEvent(event.message);
        if (message.community != widget.community.id) return;
        _append(message);
      case Event_Event.sync:
      case Event_Event.ready:
        final community = event.whichEvent() == Event_Event.sync
            ? event.sync.community
            : event.ready.community;
        if (community != widget.community.id) return;
        _scheduleReload();
      default:
        return;
    }
  }

  void _scheduleReload() {
    _reloadTimer?.cancel();
    _reloadTimer = Timer(const Duration(milliseconds: 300), () {
      if (mounted) _load(silent: true);
    });
  }

  void _append(Message message) {
    if (!_seen.add(message.key)) return;
    if (!mounted) return;
    final index = _insertIndex(message);
    final next = <Message>[..._messages]..insert(index, message);
    setState(() => _messages = next);
    _loadProfiles(<String>[message.author]);
  }

  int _insertIndex(Message message) {
    var low = 0;
    var high = _messages.length;
    while (low < high) {
      final mid = low + (high - low) ~/ 2;
      if (_compareMessages(_messages[mid], message) <= 0) {
        low = mid + 1;
      } else {
        high = mid;
      }
    }
    return low;
  }

  static int _compareMessages(Message a, Message b) {
    if (a.at != b.at) return a.at.compareTo(b.at);
    return a.id.compareTo(b.id);
  }

  /// _loadProfiles resolves names/avatars for authors not requested yet. A
  /// completed lookup that found nothing is remembered too, so an author
  /// without metadata is not re-requested. Failures are retried later.
  Future<void> _loadProfiles(Iterable<String> authors) async {
    final missing = authors
        .where(
          (author) => author.isNotEmpty && !_profilesRequested.contains(author),
        )
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    _profilesRequested.addAll(missing);
    try {
      final fetched = await widget.api.profiles(
        community: widget.community.id,
        pubkeys: missing,
      );
      if (!mounted || fetched.isEmpty) return;
      setState(() => _profiles = <String, Profile>{..._profiles, ...fetched});
    } catch (_) {
      _profilesRequested.removeAll(missing);
    }
  }

  String _channelName(String id) {
    final name = widget.channelNames[id];
    if (name != null && name.isNotEmpty) return name;
    return shortHex(id);
  }

  /// _openProfile is every author entry point in the merged feed (avatar,
  /// author name, and tapped `@mention`): the same member sheet the member
  /// list uses.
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
    // A silent reload of an empty feed keeps the loading indicator, so the
    // empty state does not flash before the tail arrives (mirrors TimelineView).
    if (!silent || _messages.isEmpty) {
      setState(() {
        _loading = true;
        _error = null;
      });
    }
    try {
      final messages = await widget.api.allHistory(
        widget.community.id,
        limit: _limit,
      );
      if (!mounted) return;
      // Keep any message that arrived on the live stream while history loaded.
      final merged = <String, Message>{
        for (final message in messages) message.key: message,
        for (final message in _messages) message.key: message,
      }.values.toList()..sort(_compareMessages);
      setState(() {
        _messages = merged;
        _seen
          ..clear()
          ..addAll(merged.map((message) => message.key));
        _loading = false;
      });
      _loadProfiles(messages.map((message) => message.author));
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _error = '$error';
        _loading = false;
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    if (_loading) {
      return LoadingStatus(label: l.loadingMessages);
    }
    if (_error != null) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(_error!, textAlign: TextAlign.center),
        ),
      );
    }
    if (_messages.isEmpty) {
      return Center(child: Text(l.noMessages));
    }
    final items = _layout();
    return ListView.builder(
      key: const Key('all-messages-list'),
      controller: _scroll,
      padding: const EdgeInsets.symmetric(vertical: 8),
      itemCount: items.length,
      itemBuilder: (context, index) {
        final item = items[index];
        if (item.day != null) {
          return _buildDateDivider(l, item.day!);
        }
        return _buildMessageRow(l, item.message!, item.showHeader);
      },
    );
  }

  List<_AllItem> _layout() {
    final items = <_AllItem>[];
    DateTime? lastDay;
    Message? prev;
    for (final message in _messages) {
      final day = DateTime(
        message.time.year,
        message.time.month,
        message.time.day,
      );
      if (lastDay == null || day != lastDay) {
        items.add(_AllItem.divider(day));
        lastDay = day;
        prev = null;
      }
      final showHeader =
          prev == null ||
          prev.author != message.author ||
          prev.channel != message.channel ||
          message.at - prev.at > _groupWindowMs;
      items.add(_AllItem.message(message, showHeader));
      prev = message;
    }
    return items;
  }

  Widget _buildDateDivider(AppLocalizations l, DateTime day) {
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
      child: Row(
        children: [
          const Expanded(child: Divider(height: 1)),
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 8),
            child: Text(
              _formatDay(l, day),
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

  Widget _buildMessageRow(
    AppLocalizations l,
    Message message,
    bool showHeader,
  ) {
    const avatarSize = 38.0;
    final author = authorLabel(message.author, _profiles[message.author]);
    return Padding(
      padding: EdgeInsets.fromLTRB(12, showHeader ? 8 : 2, 12, 2),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SizedBox(
            width: avatarSize,
            child: showHeader
                // Nudge the avatar down so it reads as centred on the author
                // name rather than floating above it (GUI-59).
                ? Padding(
                    padding: const EdgeInsets.only(top: _avatarTopInset),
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
                            style: Theme.of(context).textTheme.labelLarge
                                ?.copyWith(
                                  fontWeight: author.placeholder
                                      ? FontWeight.normal
                                      : FontWeight.bold,
                                ),
                          ),
                        ),
                      ),
                      const SizedBox(width: 6),
                      Text(
                        '#${_channelName(message.channel)}',
                        style: Theme.of(context).textTheme.labelSmall,
                      ),
                      const SizedBox(width: 6),
                      Text(
                        _formatTime(message.time),
                        style: Theme.of(context).textTheme.labelSmall?.copyWith(
                          color: AppTheme.muted(context),
                        ),
                      ),
                    ],
                  ),
                MessageBody(
                  content: message.content,
                  api: widget.api,
                  emojis: message.emojis,
                  attachments: message.media,
                  roleMentions: message.roleMentions,
                  onResolveReference: widget.api.resolveReference,
                  onResolveMention: (pubkey) => widget.api.mentionLabel(
                    pubkey,
                    community: widget.community.id,
                  ),
                  onOpenMention: _openProfile,
                  onJoinInvite: (link) async {
                    await widget.api.joinLink(link);
                  },
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }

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
}

String _formatTime(DateTime time) {
  final hour = time.hour.toString().padLeft(2, '0');
  final minute = time.minute.toString().padLeft(2, '0');
  return '$hour:$minute';
}

/// _groupWindowMs is how close (in sender milliseconds) two messages must be to
/// collapse into one author group.
const int _groupWindowMs = 5 * 60 * 1000;

/// _avatarTopInset nudges the message avatar down from the top of the author
/// name so the circle reads as vertically centred on the name rather than
/// floating above it (GUI-59).
const double _avatarTopInset = 2;

class _AllItem {
  _AllItem.divider(this.day) : message = null, showHeader = false;

  _AllItem.message(this.message, this.showHeader) : day = null;

  final DateTime? day;
  final Message? message;
  final bool showHeader;
}
