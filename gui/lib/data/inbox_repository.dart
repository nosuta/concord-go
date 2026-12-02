import 'package:flutter/foundation.dart';

import 'package:concord/api/concord_api.dart';

/// InboxRepository is the account-level Inbox read model: the DM conversation
/// list, the resolved profiles of every Inbox actor, received invites,
/// cross-community mentions with their read marker, and one thread's messages
/// per peer. It is the single owner the AppShell and the Inbox thread pane read.
class InboxRepository extends ChangeNotifier {
  InboxRepository({required this.api});

  final ConcordApi api;

  List<DmConversation> conversations = const <DmConversation>[];
  Map<String, Profile> profiles = const <String, Profile>{};
  bool conversationsLoading = false;

  List<InboxInvite> invites = const <InboxInvite>[];
  List<InboxMention> mentions = const <InboxMention>[];
  int mentionsReadAt = 0;

  final Map<String, List<DmMessage>> _threads = <String, List<DmMessage>>{};
  final Map<String, bool> _threadLoading = <String, bool>{};
  final Set<String> _loadedThreads = <String>{};
  final Set<String> _profilesRequested = <String>{};
  bool _disposed = false;

  /// threadOf returns a peer's loaded messages (empty before the first load).
  List<DmMessage> threadOf(String peer) =>
      _threads[peer] ?? const <DmMessage>[];

  bool isThreadLoading(String peer) => _threadLoading[peer] ?? false;

  /// hasThread reports whether a peer's thread has been loaded at least once.
  bool hasThread(String peer) => _loadedThreads.contains(peer);

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  /// refreshConversations reloads the DM conversation list and resolves its
  /// peers' profiles.
  Future<void> refreshConversations() async {
    conversationsLoading = true;
    _notify();
    try {
      final list = await api.dmConversations();
      await ensureProfiles(list.map((conversation) => conversation.peer));
      conversations = list;
    } catch (_) {
      // Advisory: keep the last list.
    }
    conversationsLoading = false;
    _notify();
  }

  /// refreshInvites reloads the aggregated received invites and resolves the
  /// senders' profiles.
  Future<void> refreshInvites() async {
    try {
      final list = await api.listInvites();
      await ensureProfiles(
        list.map((invite) => invite.from).where((from) => from.isNotEmpty),
      );
      invites = list;
      _notify();
    } catch (_) {
      // Advisory: keep the last list.
    }
  }

  /// refreshMentions reloads the cross-community mention box and resolves the
  /// authors' profiles.
  Future<void> refreshMentions() async {
    try {
      final result = await api.listMentions();
      await ensureProfiles(result.mentions.map((mention) => mention.author));
      mentions = result.mentions;
      mentionsReadAt = result.readAt;
      _notify();
    } catch (_) {
      // Advisory: keep the last list.
    }
  }

  /// ensureProfiles resolves any of [pubkeys] not already resolved.
  Future<void> ensureProfiles(Iterable<String> pubkeys) {
    return _resolveProfiles(pubkeys, force: false);
  }

  /// refreshProfiles re-resolves the actors whose kind-0 metadata the engine
  /// refreshed in the background. Only actors the Inbox already knows are
  /// refreshed, so an unrelated global update costs nothing.
  Future<void> refreshProfiles(Iterable<String> pubkeys) async {
    final known = <String>{
      ...profiles.keys,
      for (final conversation in conversations) conversation.peer,
      for (final invite in invites) invite.from,
      for (final mention in mentions) mention.author,
    };
    final affected = pubkeys.where(known.contains).toSet();
    if (affected.isEmpty) return;
    _profilesRequested.removeAll(affected);
    await _resolveProfiles(affected, force: true);
  }

  Future<void> _resolveProfiles(
    Iterable<String> pubkeys, {
    required bool force,
  }) async {
    final missing = pubkeys
        .where(
          (pubkey) =>
              pubkey.isNotEmpty &&
              !_profilesRequested.contains(pubkey) &&
              (force || !profiles.containsKey(pubkey)),
        )
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    _profilesRequested.addAll(missing);
    try {
      final fetched = await api.profiles(pubkeys: missing);
      if (fetched.isEmpty) return;
      profiles = <String, Profile>{...profiles, ...fetched};
      _notify();
    } catch (_) {
      _profilesRequested.removeAll(missing);
    }
  }

  /// ensureThread loads a peer's thread only if it was never loaded, so
  /// switching back to a conversation paints from memory.
  Future<void> ensureThread(String peer) {
    if (_loadedThreads.contains(peer)) return Future<void>.value();
    return refreshThread(peer);
  }

  /// refreshThread reloads a peer's thread, marks it read, and refreshes the
  /// conversation list so its unread flag clears.
  Future<void> refreshThread(String peer) async {
    _threadLoading[peer] = true;
    _notify();
    try {
      final page = await api.dmMessages(peer: peer);
      _threads[peer] = page.messages;
      _loadedThreads.add(peer);
      if (page.messages.isNotEmpty) {
        await api.markDmRead(peer: peer, at: page.messages.last.at);
      }
      _threadLoading[peer] = false;
      _notify();
      await refreshConversations();
    } catch (_) {
      _threadLoading[peer] = false;
      _notify();
    }
  }

  /// appendThread adds one sent (or live) message to a peer's thread.
  void appendThread(String peer, DmMessage message) {
    final current = _threads[peer] ?? const <DmMessage>[];
    if (current.any((existing) => existing.key == message.key)) return;
    _threads[peer] = <DmMessage>[...current, message];
    _loadedThreads.add(peer);
    _notify();
  }

  Future<void> markInviteHandled(String link, bool handled) async {
    try {
      await api.markInviteHandled(link: link, handled: handled);
    } catch (_) {}
    await refreshInvites();
  }

  Future<void> markMentionsRead() async {
    final newest = mentions.isEmpty ? 0 : mentions.first.at;
    if (newest <= mentionsReadAt) return;
    try {
      await api.markMentionsRead(at: newest);
    } catch (_) {}
    await refreshMentions();
  }

  void clear() {
    conversations = const <DmConversation>[];
    profiles = const <String, Profile>{};
    conversationsLoading = false;
    invites = const <InboxInvite>[];
    mentions = const <InboxMention>[];
    mentionsReadAt = 0;
    _threads.clear();
    _threadLoading.clear();
    _loadedThreads.clear();
    _profilesRequested.clear();
    _notify();
  }

  @override
  void dispose() {
    _disposed = true;
    _threads.clear();
    super.dispose();
  }
}
