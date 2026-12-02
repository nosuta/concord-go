import 'dart:async';

import 'package:flutter/foundation.dart';

import 'package:concord/api/concord_api.dart';

/// CommunityRepository owns the account's community rail: the list, its loading
/// state, and the channel last open in each community (so returning to a
/// community reopens the same channel instead of the first).
class CommunityRepository extends ChangeNotifier {
  CommunityRepository({required this.api});

  final ConcordApi api;

  static const Duration freshFor = Duration(seconds: 10);
  static const int maxLastChannels = 64;

  /// pendingRetry is the re-list interval used while the engine is still
  /// fetching the account's Community List. The fetch itself is bounded (10s in
  /// the engine) and each poll is cheap: List serves the local view and only the
  /// background fetch waits on relays.
  static const Duration pendingRetry = Duration(milliseconds: 800);

  List<Community> communities = const <Community>[];
  bool loading = false;

  /// pending is true while an empty [communities] is not yet confirmed: the
  /// engine has not finished fetching the account's Community List, so the
  /// account may still turn out to have communities. The rail keeps its startup
  /// spinner until it clears instead of flashing the no-communities empty state
  /// at an account that has some.
  bool pending = false;
  DateTime? fetchedAt;

  final Map<String, String> _lastChannels = <String, String>{};
  Timer? _pendingRetry;
  bool _disposed = false;

  bool get isFresh {
    final at = fetchedAt;
    return at != null &&
        DateTime.now().difference(at) < freshFor &&
        communities.isNotEmpty;
  }

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  /// ensure loads the rail unless it is fresh.
  Future<void> ensure() async {
    if (isFresh) return;
    await refresh();
  }

  /// refresh reloads the community list.
  Future<void> refresh() async {
    loading = true;
    _notify();
    try {
      final rail = await api.listCommunities();
      communities = rail.communities;
      pending = rail.pending;
      fetchedAt = DateTime.now();
    } catch (_) {
      // Advisory: keep the last list. A failed read also ends the "unconfirmed
      // empty rail" state, so the rail falls back to the empty state instead of
      // polling a broken engine forever.
      pending = false;
    }
    loading = false;
    _schedulePendingRetry();
    _notify();
  }

  /// _schedulePendingRetry re-lists while the engine reports an unconfirmed
  /// empty rail, so the spinner ends as soon as the Community List fetch
  /// settles. Without it nothing would tell the rail to look again when the
  /// account turns out to have no communities at all (no Ready event fires).
  void _schedulePendingRetry() {
    _pendingRetry?.cancel();
    _pendingRetry = null;
    if (_disposed || !pending || communities.isNotEmpty) return;
    _pendingRetry = Timer(pendingRetry, () {
      _pendingRetry = null;
      if (!_disposed) unawaited(refresh());
    });
  }

  /// setCommunities replaces the list from an optimistic update or a join.
  void setCommunities(List<Community> list) {
    communities = list;
    pending = false;
    fetchedAt = DateTime.now();
    _pendingRetry?.cancel();
    _pendingRetry = null;
    _notify();
  }

  /// lastChannel returns the id of the channel last open in [community].
  String? lastChannel(String community) => _lastChannels[community];

  void putLastChannel(String community, String channel) {
    if (channel.isEmpty) return;
    _lastChannels.remove(community);
    _lastChannels[community] = channel;
    while (_lastChannels.length > maxLastChannels) {
      _lastChannels.remove(_lastChannels.keys.first);
    }
  }

  void clear() {
    communities = const <Community>[];
    loading = false;
    pending = false;
    fetchedAt = null;
    _lastChannels.clear();
    _pendingRetry?.cancel();
    _pendingRetry = null;
    _notify();
  }

  @override
  void dispose() {
    _disposed = true;
    _pendingRetry?.cancel();
    _pendingRetry = null;
    communities = const <Community>[];
    _lastChannels.clear();
    super.dispose();
  }
}
