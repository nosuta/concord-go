import 'dart:async';

import 'package:flutter/foundation.dart';

import 'package:concord/api/concord_api.dart';

/// DiscoverRepository owns the Discover directory for one account: the
/// accumulated listings, the search query, kind-0 profiles for the inviters,
/// the account's joined communities, and the keyset cursor. It survives
/// navigation, so returning to Discover paints from memory instead of
/// re-streaming; the engine's persisted snapshot covers a cold start.
///
/// Search is client-side over the resolved listings (the kind-3314
/// announcements carry only an invite link, so there is no relay-side text to
/// match). Infinite scroll appends older pages to the same canonical list, and
/// an active search auto-loads a bounded number of extra pages so matches
/// beyond the first page surface.
class DiscoverRepository extends ChangeNotifier {
  DiscoverRepository({required this.api});

  final ConcordApi api;

  /// _bySigner is the canonical set keyed by link signer; [_order] is the
  /// newest-first view, rebuilt lazily when [_dirty].
  final Map<String, DiscoveredCommunity> _bySigner =
      <String, DiscoveredCommunity>{};
  List<DiscoveredCommunity> _order = const <DiscoveredCommunity>[];
  bool _dirty = false;

  /// profiles are the inviters' kind-0 metadata, resolved in batches.
  Map<String, Profile> profiles = const <String, Profile>{};

  /// joined is the set of community ids the account already belongs to, so
  /// their cards offer Open instead of Join.
  Set<String> joined = const <String>{};

  /// query is the active search text (case-insensitive substring match).
  String query = '';

  bool loading = true;
  bool failed = false;
  bool loadingMore = false;

  /// nextCursor is the `until` for the next, older page, or 0 at the end.
  int nextCursor = 0;

  StreamSubscription<DiscoverUpdate>? _sub;
  Timer? _retryTimer;
  Timer? _profileTimer;
  final Set<String> _pendingInviters = <String>{};
  int _emptyRetries = 0;
  int _searchPages = 0;
  bool _started = false;
  bool _streaming = false;
  bool _disposed = false;

  /// _pageAdded records whether the current load-more page introduced a new
  /// listing, so an inclusive cursor that repeats the boundary page cannot loop.
  bool _pageAdded = false;

  static const int _maxEmptyRetries = 5;
  static const Duration _emptyRetryDelay = Duration(milliseconds: 1500);
  static const int _maxSearchPages = 6;

  /// communities is the canonical newest-first list.
  List<DiscoveredCommunity> get communities {
    if (_dirty) {
      _order = _bySigner.values.toList()
        ..sort((a, b) {
          if (a.createdAt != b.createdAt) {
            return b.createdAt.compareTo(a.createdAt);
          }
          return a.linkSigner.compareTo(b.linkSigner);
        });
      _dirty = false;
    }
    return _order;
  }

  /// hasMore reports whether an older page exists.
  bool get hasMore => nextCursor != 0;

  /// visible is the canonical list filtered by [query].
  List<DiscoveredCommunity> get visible {
    final q = query.trim().toLowerCase();
    if (q.isEmpty) return communities;
    return communities.where((community) => _matches(community, q)).toList();
  }

  /// _matches searches the resolved fields plus the inviter's display name. The
  /// announcement itself carries no metadata, so relay-side search is not an
  /// option.
  bool _matches(DiscoveredCommunity c, String q) {
    if (c.name.toLowerCase().contains(q)) return true;
    if (c.description.toLowerCase().contains(q)) return true;
    if (c.community.toLowerCase().contains(q)) return true;
    if (c.linkSigner.toLowerCase().contains(q)) return true;
    if (c.inviter.toLowerCase().contains(q)) return true;
    for (final relay in c.relays) {
      if (relay.toLowerCase().contains(q)) return true;
    }
    final label = profiles[c.inviter]?.label ?? '';
    return label.toLowerCase().contains(q);
  }

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  @override
  void addListener(VoidCallback listener) {
    super.addListener(listener);
    // Resume a retry that was paused when the last listener detached (the
    // screen was unmounted), so re-entering Discover keeps trying after login.
    if (_started &&
        !_streaming &&
        _retryTimer == null &&
        communities.isEmpty &&
        _emptyRetries < _maxEmptyRetries) {
      _scheduleEmptyRetry();
    }
  }

  @override
  void removeListener(VoidCallback listener) {
    super.removeListener(listener);
    // No listeners means the screen is gone: cancel timers so nothing runs (or
    // leaks) in the background. State is kept for the next mount.
    if (!hasListeners) {
      _retryTimer?.cancel();
      _retryTimer = null;
      _profileTimer?.cancel();
      _profileTimer = null;
    }
  }

  void _scheduleEmptyRetry() {
    _emptyRetries++;
    _retryTimer = Timer(_emptyRetryDelay, () {
      _retryTimer = null;
      if (!_disposed) _subscribe(until: 0);
    });
  }

  /// ensure starts the directory stream once; later mounts reuse the state.
  void ensure() {
    if (_started) return;
    _started = true;
    _subscribe(until: 0);
  }

  /// retry restarts the first page with a fresh retry budget.
  void retry() {
    _emptyRetries = 0;
    _subscribe(until: 0);
  }

  /// setQuery updates the search text.
  void setQuery(String value) {
    if (query == value) return;
    query = value;
    _searchPages = 0;
    _notify();
    // Widen an active search by one page immediately, so a match beyond the
    // first page does not require scrolling.
    if (value.trim().isNotEmpty && hasMore) loadMore();
  }

  /// loadMore fetches the next, older page (infinite scroll).
  void loadMore() {
    if (loadingMore || nextCursor == 0) return;
    _subscribe(until: nextCursor, more: true);
  }

  Future<void> _loadJoined() async {
    try {
      final rail = await api.listCommunities();
      if (_disposed) return;
      joined = <String>{for (final community in rail.communities) community.id};
      _notify();
    } catch (_) {
      // Best-effort: a failure leaves every card on Join.
    }
  }

  void _subscribe({required int until, bool more = false}) {
    _sub?.cancel();
    _retryTimer?.cancel();
    _pageAdded = false;
    if (more) {
      loadingMore = true;
    } else {
      loading = true;
      failed = false;
      _loadJoined();
    }
    _streaming = true;
    _notify();
    _sub = api
        .streamDiscoverCommunities(until: until)
        .listen(
          (update) => _onUpdate(update, more: more),
          onError: (_) => _onEnd(failed: true, more: more),
          onDone: () => _onEnd(failed: false, more: more),
        );
  }

  void _onUpdate(DiscoverUpdate update, {required bool more}) {
    switch (update) {
      case DiscoverListing(:final community):
        _emptyRetries = 0;
        loading = false;
        loadingMore = false;
        if (community.removed) {
          if (_bySigner.remove(community.linkSigner) != null) _dirty = true;
        } else {
          if (!_bySigner.containsKey(community.linkSigner)) _pageAdded = true;
          _bySigner[community.linkSigner] = community;
          _dirty = true;
        }
        _notify();
        _queueProfile(community.inviter);
      case DiscoverPageEnd(:final nextCursor):
        // An inclusive keyset cursor can repeat the boundary page; stop when a
        // load-more page added nothing new, so scrolling cannot loop.
        this.nextCursor = (more && !_pageAdded) ? 0 : nextCursor;
        loading = false;
        loadingMore = false;
        _notify();
    }
  }

  void _onEnd({required bool failed, required bool more}) {
    if (_disposed) return;
    _streaming = false;
    if (more) {
      loadingMore = false;
      _notify();
      return;
    }
    // A right-after-login stream can end empty before the engine has relays;
    // retry so it re-resolves the now-configured engine.
    if (communities.isEmpty && _emptyRetries < _maxEmptyRetries) {
      _scheduleEmptyRetry();
      return;
    }
    // Auto-widen an active search until a match appears or the budget is spent.
    if (query.trim().isNotEmpty &&
        visible.isEmpty &&
        hasMore &&
        _searchPages < _maxSearchPages) {
      _searchPages++;
      loading = false;
      _notify();
      loadMore();
      return;
    }
    loading = false;
    if (failed && communities.isEmpty) this.failed = true;
    _notify();
  }

  /// _queueProfile schedules a batched kind-0 lookup for a newly seen inviter.
  void _queueProfile(String inviter) {
    if (inviter.isEmpty || profiles.containsKey(inviter)) return;
    if (!_pendingInviters.add(inviter)) return;
    _profileTimer ??= Timer(const Duration(milliseconds: 250), _loadProfiles);
  }

  Future<void> _loadProfiles() async {
    _profileTimer = null;
    final pending = _pendingInviters.toList();
    _pendingInviters.clear();
    if (pending.isEmpty) return;
    try {
      final resolved = await api.profiles(pubkeys: pending);
      if (_disposed || resolved.isEmpty) return;
      profiles = <String, Profile>{...profiles, ...resolved};
      _notify();
    } catch (_) {
      // Best-effort: the card keeps the npub placeholder.
    }
  }

  @override
  void dispose() {
    _disposed = true;
    _sub?.cancel();
    _retryTimer?.cancel();
    _profileTimer?.cancel();
    super.dispose();
  }
}
