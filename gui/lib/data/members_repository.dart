import 'dart:async';

import 'package:flutter/foundation.dart';

import 'package:concord/api/concord_api.dart';

/// MembersData is one community's member panel read model: the loaded pages,
/// role definitions, bans, and the profiles resolved for visible rows.
@immutable
class MembersData {
  const MembersData({
    this.members = const <Member>[],
    this.total = 0,
    this.groupCounts = const <String, int>{},
    this.roles = const <Role>[],
    this.bans = const <String>{},
    this.profiles = const <String, Profile>{},
    this.query = '',
    this.loading = false,
    this.loadingMore = false,
    this.error,
    this.fetchedAt,
  });

  final List<Member> members;
  final int total;
  final Map<String, int> groupCounts;
  final List<Role> roles;
  final Set<String> bans;
  final Map<String, Profile> profiles;

  /// query the currently loaded page was fetched for. The panel caches only the
  /// default (empty) query across remounts; a search result is transient.
  final String query;
  final bool loading;
  final bool loadingMore;
  final Object? error;
  final DateTime? fetchedAt;

  /// roleMap indexes roles by id so a row resolves its role in O(1).
  Map<String, Role> get roleMap =>
      <String, Role>{for (final role in roles) role.id: role};

  MembersData copyWith({
    List<Member>? members,
    int? total,
    Map<String, int>? groupCounts,
    List<Role>? roles,
    Set<String>? bans,
    Map<String, Profile>? profiles,
    String? query,
    bool? loading,
    bool? loadingMore,
    Object? error,
    bool clearError = false,
    DateTime? fetchedAt,
  }) {
    return MembersData(
      members: members ?? this.members,
      total: total ?? this.total,
      groupCounts: groupCounts ?? this.groupCounts,
      roles: roles ?? this.roles,
      bans: bans ?? this.bans,
      profiles: profiles ?? this.profiles,
      query: query ?? this.query,
      loading: loading ?? this.loading,
      loadingMore: loadingMore ?? this.loadingMore,
      error: clearError ? null : (error ?? this.error),
      fetchedAt: fetchedAt ?? this.fetchedAt,
    );
  }
}

/// MembersRepository owns the member panel's read model for a community. The
/// memberlist is paged (a 100k-member community is never fetched whole) and
/// profiles are resolved lazily for visible rows.
class MembersRepository extends ChangeNotifier {
  MembersRepository({required this.api});

  final ConcordApi api;

  static const Duration freshFor = Duration(seconds: 20);
  static const int pageSize = 200;

  final Map<String, MembersData> _data = <String, MembersData>{};
  final Map<String, Set<String>> _profilesRequested = <String, Set<String>>{};
  bool _disposed = false;

  MembersData? state(String community) => _data[community];

  bool _isFresh(MembersData data) {
    final at = data.fetchedAt;
    return at != null &&
        DateTime.now().difference(at) < freshFor &&
        data.query.isEmpty &&
        data.members.isNotEmpty;
  }

  MembersData _current(String key) => _data[key] ?? const MembersData();

  void _update(String key, MembersData Function(MembersData) change) {
    final updated = change(_current(key));
    _data.remove(key);
    _data[key] = updated;
    if (!_disposed) notifyListeners();
  }

  /// ensure loads the default (unsearched) page unless it is fresh.
  Future<void> ensure(String community) {
    final current = _data[community];
    if (current != null && _isFresh(current)) return Future<void>.value();
    return refresh(community, query: '');
  }

  /// refresh reloads the first page plus roles and bans for [query].
  Future<void> refresh(String community, {String query = ''}) async {
    _update(
      community,
      (data) => data.copyWith(loading: true, query: query, clearError: true),
    );
    try {
      final pageFuture = api.listMemberPage(
        community: community,
        query: query,
        limit: pageSize,
        grouped: true,
      );
      final rolesFuture = api.roles(community);
      final bansFuture = api.banlist(community);
      final page = await pageFuture;
      final roles = await rolesFuture;
      final bans = await bansFuture;
      _update(
        community,
        (data) => data.copyWith(
          members: page.members,
          total: page.total,
          groupCounts: page.groupCounts,
          roles: roles,
          bans: bans.toSet(),
          loading: false,
          clearError: true,
          fetchedAt: DateTime.now(),
        ),
      );
    } catch (error) {
      _update(community, (data) => data.copyWith(loading: false, error: error));
      rethrow;
    }
  }

  /// loadMore appends the next page.
  Future<void> loadMore(String community, {String query = ''}) async {
    final current = _current(community);
    if (current.loadingMore ||
        current.loading ||
        current.members.length >= current.total) {
      return;
    }
    _update(community, (data) => data.copyWith(loadingMore: true));
    try {
      final page = await api.listMemberPage(
        community: community,
        query: query,
        offset: current.members.length,
        limit: pageSize,
        grouped: true,
      );
      _update(
        community,
        (data) => data.copyWith(
          members: <Member>[...data.members, ...page.members],
          total: page.total,
          groupCounts: page.groupCounts,
          loadingMore: false,
        ),
      );
    } catch (_) {
      // A failed page is advisory; scrolling again retries.
      _update(community, (data) => data.copyWith(loadingMore: false));
    }
  }

  /// ensureProfiles resolves names/avatars for the given pubkeys. A lookup that
  /// found nothing is remembered so it is not repeated.
  Future<void> ensureProfiles(
    String community,
    Iterable<String> pubkeys,
  ) {
    return _resolveProfiles(community, pubkeys, force: false);
  }

  /// refreshProfiles re-resolves the pubkeys whose kind-0 metadata the engine
  /// refreshed in the background. Only keys this community already knows are
  /// refreshed, so an unrelated global update costs nothing.
  Future<void> refreshProfiles(
    String community,
    Iterable<String> pubkeys,
  ) async {
    final data = _data[community];
    if (data == null) return;
    final known = <String>{
      for (final member in data.members) member.pubkey,
      ...data.profiles.keys,
    };
    final affected = pubkeys.where(known.contains).toSet();
    if (affected.isEmpty) return;
    _profilesRequested[community]?.removeAll(affected);
    await _resolveProfiles(community, affected, force: true);
  }

  Future<void> _resolveProfiles(
    String community,
    Iterable<String> pubkeys, {
    required bool force,
  }) async {
    final requested = _profilesRequested.putIfAbsent(community, () => <String>{});
    final current = _current(community);
    final missing = pubkeys
        .where(
          (pubkey) =>
              pubkey.isNotEmpty &&
              !requested.contains(pubkey) &&
              (force || !current.profiles.containsKey(pubkey)),
        )
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    requested.addAll(missing);
    try {
      final fetched = await api.profiles(community: community, pubkeys: missing);
      if (fetched.isEmpty) return;
      _update(
        community,
        (data) => data.copyWith(
          profiles: <String, Profile>{...data.profiles, ...fetched},
        ),
      );
    } catch (_) {
      requested.removeAll(missing);
    }
  }

  void clear() {
    _data.clear();
    _profilesRequested.clear();
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _data.clear();
    _profilesRequested.clear();
    super.dispose();
  }
}
