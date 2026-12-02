import 'dart:async';

import 'package:flutter/foundation.dart';

import 'package:concord/api/concord_api.dart';

/// TimelineData is one channel timeline's read model: the stored page, its
/// thread rows, reactions, resolved profiles, role colors, and pins. It is
/// immutable; [TimelineRepository] replaces it on every change.
@immutable
class TimelineData {
  const TimelineData({
    this.messages = const <Message>[],
    this.threadReplies = const <ThreadReply>[],
    this.threadCounts = const <String, int>{},
    this.reactions = const <String, List<Reaction>>{},
    this.profiles = const <String, Profile>{},
    this.memberRoles = const <String, List<String>>{},
    this.roles = const <Role>[],
    this.pins = const <PinnedMessage>[],
    this.hasMore = false,
    this.keyRotatedAt = 0,
    this.loading = false,
    this.error,
    this.fetchedAt,
  });

  final List<Message> messages;
  final List<ThreadReply> threadReplies;
  final Map<String, int> threadCounts;
  final Map<String, List<Reaction>> reactions;
  final Map<String, Profile> profiles;
  final Map<String, List<String>> memberRoles;
  final List<Role> roles;
  final List<PinnedMessage> pins;
  final bool hasMore;
  final int keyRotatedAt;

  /// loading is the initial load with no data yet (the view shows a spinner).
  final bool loading;
  final Object? error;
  final DateTime? fetchedAt;

  bool get isEmpty => messages.isEmpty && threadReplies.isEmpty;

  bool isPinned(String id) {
    for (final pin in pins) {
      if (pin.id == id) return true;
    }
    return false;
  }

  TimelineData copyWith({
    List<Message>? messages,
    List<ThreadReply>? threadReplies,
    Map<String, int>? threadCounts,
    Map<String, List<Reaction>>? reactions,
    Map<String, Profile>? profiles,
    Map<String, List<String>>? memberRoles,
    List<Role>? roles,
    List<PinnedMessage>? pins,
    bool? hasMore,
    int? keyRotatedAt,
    bool? loading,
    Object? error,
    bool clearError = false,
    DateTime? fetchedAt,
  }) {
    return TimelineData(
      messages: messages ?? this.messages,
      threadReplies: threadReplies ?? this.threadReplies,
      threadCounts: threadCounts ?? this.threadCounts,
      reactions: reactions ?? this.reactions,
      profiles: profiles ?? this.profiles,
      memberRoles: memberRoles ?? this.memberRoles,
      roles: roles ?? this.roles,
      pins: pins ?? this.pins,
      hasMore: hasMore ?? this.hasMore,
      keyRotatedAt: keyRotatedAt ?? this.keyRotatedAt,
      loading: loading ?? this.loading,
      error: clearError ? null : (error ?? this.error),
      fetchedAt: fetchedAt ?? this.fetchedAt,
    );
  }
}

/// TimelineRepository is the single owner of every channel timeline's read
/// model. A view calls [ensure] on mount and renders [state]; live events call
/// [append], and the ancillary reads ([refreshThreadReplies], [refreshReactions],
/// [refreshRoles], [refreshPins], [ensureProfiles], [ensureMemberRoles]) update
/// the same state and notify listeners.
///
/// Blocks below are the same values the widget used to cache itself, so the
/// freshness window and message tail bounds match the previous L1 cache.
class TimelineRepository extends ChangeNotifier {
  TimelineRepository({required this.api});

  final ConcordApi api;

  static const Duration freshFor = Duration(seconds: 10);
  static const int pageSize = 50;
  static const int maxTimelines = 64;

  final Map<String, TimelineData> _data = <String, TimelineData>{};
  // _seen dedupes message keys per channel across the live stream and reloads.
  final Map<String, Set<String>> _seen = <String, Set<String>>{};
  // _profilesRequested / _memberRolesRequested remember lookups that found
  // nothing, so they are not repeated on every rebuild.
  final Map<String, Set<String>> _profilesRequested = <String, Set<String>>{};
  final Map<String, Set<String>> _memberRolesRequested = <String, Set<String>>{};
  final Map<String, Future<void>> _pending = <String, Future<void>>{};
  bool _disposed = false;

  static String key(String community, String channel) =>
      '$community\u0000$channel';

  /// state returns the current read model for a channel, or null when nothing
  /// has loaded yet.
  TimelineData? state(String community, String channel) =>
      _data[key(community, channel)];

  bool _isFresh(TimelineData data) {
    final at = data.fetchedAt;
    return at != null &&
        DateTime.now().difference(at) < freshFor &&
        !data.isEmpty;
  }

  TimelineData _current(String k) => _data[k] ?? const TimelineData();

  void _update(String k, TimelineData Function(TimelineData) change) {
    final updated = change(_current(k));
    // Re-insert to make it the most-recently-used entry for LRU eviction.
    _data.remove(k);
    _data[k] = updated;
    while (_data.length > maxTimelines) {
      _data.remove(_data.keys.first);
    }
    if (!_disposed) notifyListeners();
  }

  /// ensure loads the channel if its state is missing or stale. A fresh state is
  /// served as-is (no RPC).
  Future<void> ensure(String community, String channel) {
    final k = key(community, channel);
    final current = _data[k];
    if (current != null && _isFresh(current)) return Future<void>.value();
    return refreshMessages(community, channel, silent: current != null);
  }

  /// refreshMessages reloads the stored page (merged with any live messages),
  /// then refreshes thread replies and reactions behind it.
  Future<void> refreshMessages(
    String community,
    String channel, {
    bool silent = false,
  }) {
    final k = key(community, channel);
    final pending = _pending[k];
    if (pending != null) return pending;
    if (!silent || _data[k] == null) {
      _update(k, (data) => data.copyWith(loading: true, clearError: true));
    }
    final future = _doRefreshMessages(community, channel, k);
    _pending[k] = future;
    future.whenComplete(() => _pending.remove(k)).ignore();
    return future;
  }

  Future<void> _doRefreshMessages(
    String community,
    String channel,
    String k,
  ) async {
    try {
      // One composite round-trip replaces the History + ThreadReplies +
      // ReactionSummaries + Pins + Roles fan-out on open (RPC_TODO R3). The
      // granular calls stay for incremental refresh (loadOlder, live
      // reactions, pin/role changes).
      final page = await api.openChannel(community, channel, limit: pageSize);
      final existing = _current(k).messages;
      final merged = <String, Message>{
        for (final message in page.messages) message.key: message,
        for (final message in existing) message.key: message,
      }.values.toList()
        ..sort(_compareMessages);
      _seen[k] = merged.map((message) => message.key).toSet();
      final counts = <String, int>{};
      for (final reply in page.threadReplies) {
        counts[reply.root] = (counts[reply.root] ?? 0) + 1;
      }
      _update(
        k,
        (data) => data.copyWith(
          messages: merged,
          threadReplies: page.threadReplies,
          threadCounts: counts,
          // Merge so reactions already loaded for older pages survive a
          // refresh that only covers the newest page.
          reactions: <String, List<Reaction>>{
            ...data.reactions,
            ...page.reactions,
          },
          pins: page.pins,
          roles: page.roles,
          hasMore: page.more,
          keyRotatedAt: page.keyRotatedAt,
          loading: false,
          clearError: true,
          fetchedAt: DateTime.now(),
        ),
      );
    } catch (error) {
      _update(
        k,
        (data) => data.copyWith(loading: false, error: error),
      );
      rethrow;
    }
  }

  /// loadFromAnchor opens the channel at a specific message: the anchor plus the
  /// newer messages after it, merged with anything already loaded.
  Future<void> loadFromAnchor(
    String community,
    String channel,
    String id,
    int at,
  ) async {
    final k = key(community, channel);
    _update(k, (data) => data.copyWith(loading: true, clearError: true));
    try {
      final page = await api.historyFrom(
        community,
        channel,
        at: at,
        id: id,
        limit: pageSize,
      );
      final existing = _current(k).messages;
      final merged = <String, Message>{
        for (final message in page.messages) message.key: message,
        for (final message in existing) message.key: message,
      }.values.toList()
        ..sort(_compareMessages);
      _seen[k] = merged.map((message) => message.key).toSet();
      _update(
        k,
        (data) => data.copyWith(
          messages: merged,
          // Older messages always remain before the anchor.
          hasMore: true,
          keyRotatedAt: page.keyRotatedAt,
          loading: false,
          clearError: true,
          fetchedAt: DateTime.now(),
        ),
      );
      unawaited(refreshThreadReplies(community, channel));
      unawaited(refreshReactions(community, channel));
    } catch (error) {
      _update(k, (data) => data.copyWith(loading: false, error: error));
      rethrow;
    }
  }

  /// loadOlder prepends the previous stored page. It is a no-op while a page is
  /// already loading or no older page exists.
  Future<void> loadOlder(String community, String channel) async {
    final k = key(community, channel);
    final current = _data[k];
    if (current == null ||
        current.loading ||
        !current.hasMore ||
        current.messages.isEmpty) {
      return;
    }
    try {
      final page = await api.history(
        community,
        channel,
        before: current.messages.first,
      );
      final seen = _seen.putIfAbsent(k, () => <String>{});
      final fresh = page.messages
          .where((message) => !seen.contains(message.key))
          .toList();
      seen.addAll(fresh.map((message) => message.key));
      _update(
        k,
        (data) => data.copyWith(
          messages: <Message>[...fresh, ...data.messages],
          hasMore: page.more,
        ),
      );
      unawaited(refreshReactions(community, channel));
    } catch (_) {
      // Older history is advisory; scrolling again retries.
    }
  }

  /// append inserts one live message, keeping the list in engine order.
  void append(String community, String channel, Message message) {
    final k = key(community, channel);
    final seen = _seen.putIfAbsent(k, () => <String>{});
    if (!seen.add(message.key)) return;
    final messages = _current(k).messages;
    final index = _insertIndex(messages, message);
    final next = <Message>[...messages]..insert(index, message);
    _update(k, (data) => data.copyWith(messages: next));
  }

  /// refreshThreadReplies reloads the channel's kind-1111 rows and reply counts.
  Future<void> refreshThreadReplies(String community, String channel) async {
    final k = key(community, channel);
    try {
      final page = await api.threadReplies(
        community: community,
        channel: channel,
        root: '',
      );
      if (_disposed || _data[k] == null) return;
      final counts = <String, int>{};
      for (final reply in page.replies) {
        counts[reply.root] = (counts[reply.root] ?? 0) + 1;
      }
      _update(
        k,
        (data) => data.copyWith(threadReplies: page.replies, threadCounts: counts),
      );
    } catch (_) {
      // Thread rows are advisory; a later reload retries.
    }
  }

  /// refreshReactions refetches the NIP-25 tallies for the loaded messages.
  Future<void> refreshReactions(String community, String channel) async {
    final k = key(community, channel);
    final targets = _current(k)
        .messages
        .map((message) => message.id)
        .where((id) => id.isNotEmpty)
        .toList();
    if (targets.isEmpty) {
      if (_current(k).reactions.isNotEmpty) {
        _update(k, (data) => data.copyWith(reactions: const <String, List<Reaction>>{}));
      }
      return;
    }
    try {
      final fetched = await api.reactionSummaries(
        community: community,
        channel: channel,
        targets: targets,
      );
      _update(k, (data) => data.copyWith(reactions: fetched));
    } catch (_) {
      // Reaction pills are advisory.
    }
  }

  /// refreshPins reloads the CORD-04 §7 Pin List.
  Future<void> refreshPins(String community, String channel) async {
    final k = key(community, channel);
    try {
      final pins = await api.pins(community: community, channel: channel);
      _update(k, (data) => data.copyWith(pins: pins));
    } catch (_) {
      // Pins are advisory.
    }
  }

  /// refreshRoles reloads the community's role definitions and resolves the
  /// role ids of the authors currently loaded.
  Future<void> refreshRoles(String community, String channel) async {
    final k = key(community, channel);
    try {
      final roles = await api.roles(community);
      _update(k, (data) => data.copyWith(roles: roles));
      await ensureMemberRoles(
        community,
        channel,
        _current(k).messages.map((message) => message.author),
      );
    } catch (_) {
      // Roles are advisory.
    }
  }

  /// ensureProfiles resolves names/avatars for authors not yet looked up.
  Future<void> ensureProfiles(
    String community,
    String channel,
    Iterable<String> authors,
  ) {
    return _resolveProfiles(community, channel, authors, force: false);
  }

  /// refreshProfiles re-resolves the authors whose kind-0 metadata the engine
  /// refreshed in the background. Only authors this channel already knows are
  /// refreshed, so an unrelated global update costs nothing.
  Future<void> refreshProfiles(
    String community,
    String channel,
    Iterable<String> pubkeys,
  ) async {
    final k = key(community, channel);
    final data = _data[k];
    if (data == null) return;
    final known = <String>{
      for (final message in data.messages) message.author,
      ...data.profiles.keys,
    };
    final affected = pubkeys.where(known.contains).toSet();
    if (affected.isEmpty) return;
    _profilesRequested[k]?.removeAll(affected);
    await _resolveProfiles(community, channel, affected, force: true);
  }

  Future<void> _resolveProfiles(
    String community,
    String channel,
    Iterable<String> authors, {
    required bool force,
  }) async {
    final k = key(community, channel);
    final requested = _profilesRequested.putIfAbsent(k, () => <String>{});
    final current = _current(k);
    final missing = authors
        .where(
          (author) =>
              author.isNotEmpty &&
              !requested.contains(author) &&
              (force || !current.profiles.containsKey(author)),
        )
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    requested.addAll(missing);
    try {
      final fetched = await api.profiles(
        community: community,
        pubkeys: missing,
      );
      if (fetched.isEmpty) return;
      _update(
        k,
        (data) => data.copyWith(
          profiles: <String, Profile>{...data.profiles, ...fetched},
        ),
      );
    } catch (_) {
      requested.removeAll(missing);
    }
  }

  /// ensureMemberRoles resolves role ids only for the given authors, so opening
  /// a channel never loads the whole memberlist.
  Future<void> ensureMemberRoles(
    String community,
    String channel,
    Iterable<String> authors,
  ) async {
    final k = key(community, channel);
    final current = _current(k);
    final requested = _memberRolesRequested.putIfAbsent(k, () => <String>{});
    final missing = authors
        .where(
          (author) =>
              author.isNotEmpty &&
              !current.memberRoles.containsKey(author) &&
              !requested.contains(author),
        )
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    requested.addAll(missing);
    try {
      final members = await api.listMembers(community, pubkeys: missing);
      _update(k, (data) {
        final roles = <String, List<String>>{...data.memberRoles};
        for (final member in members) {
          roles[member.pubkey] = member.roleIds;
        }
        for (final author in missing) {
          roles.putIfAbsent(author, () => const <String>[]);
        }
        return data.copyWith(memberRoles: roles);
      });
    } catch (_) {
      requested.removeAll(missing);
    }
  }

  void clear() {
    _data.clear();
    _seen.clear();
    _profilesRequested.clear();
    _memberRolesRequested.clear();
    _pending.clear();
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _data.clear();
    _pending.clear();
    super.dispose();
  }

  static int _insertIndex(List<Message> messages, Message message) {
    var low = 0;
    var high = messages.length;
    while (low < high) {
      final mid = low + (high - low) ~/ 2;
      if (_compareMessages(messages[mid], message) <= 0) {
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
}
