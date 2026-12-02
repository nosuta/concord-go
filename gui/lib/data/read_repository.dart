import 'package:flutter/foundation.dart';

/// Lifecycle of one key's value inside a [ReadRepository].
enum ReadStatus {
  /// Nothing has been requested or stored for the key yet.
  absent,

  /// A load is in flight. An older value may still be present.
  loading,

  /// The last load (or [ReadRepository.put]) succeeded.
  ready,

  /// The last load failed. An older value may still be present.
  error,
}

/// ReadEntry is the repository's per-key state: the last value (if any), the
/// lifecycle status, when it was fetched, and the last error.
@immutable
class ReadEntry<V> {
  const ReadEntry({
    this.value,
    this.status = ReadStatus.absent,
    this.fetchedAt,
    this.error,
  });

  final V? value;
  final ReadStatus status;
  final DateTime? fetchedAt;
  final Object? error;

  bool get hasValue => value != null;
  bool get isLoading => status == ReadStatus.loading;
}

/// ReadRepository is the shared read model for one kind of data, keyed by an id
/// (a community, a channel, a peer, ...). It replaces the per-widget
/// "read cache, decide fresh, fetch, write cache" dance with a single owner:
///
/// - [ensure] returns a fresh value immediately when one is cached, otherwise
///   loads it.
/// - [refresh] always loads, coalescing concurrent calls for the same key.
/// - [put] applies a live update without a fetch.
/// - listeners are notified on every state change, so a view can render purely
///   from the repository ([peek]/[entry]) instead of holding its own copy.
///
/// Storage is bounded by [maxEntries] (least-recently-used eviction). A value
/// for which [isEmpty] returns true is still served (so an empty view can paint)
/// but never counts as fresh, so [ensure] keeps retrying it.
class ReadRepository<K, V> extends ChangeNotifier {
  ReadRepository({
    required this.load,
    this.freshFor = Duration.zero,
    this.maxEntries = 32,
    this.isEmpty,
  });

  /// load fetches the value for a key. It is the only network/RPC entry point.
  final Future<V> Function(K key) load;

  /// freshFor is how long a ready value is served by [ensure] before a refresh.
  /// Zero means every [ensure] refetches.
  final Duration freshFor;

  /// maxEntries bounds the number of retained keys (LRU eviction).
  final int maxEntries;

  /// isEmpty marks a value that must not be treated as fresh (an empty list is
  /// still returned by [peek]/[entry], but [ensure] refetches it).
  final bool Function(V value)? isEmpty;

  final Map<K, ReadEntry<V>> _entries = <K, ReadEntry<V>>{};
  final Map<K, Future<V>> _pending = <K, Future<V>>{};
  bool _disposed = false;

  /// peek returns the last value for [key] without loading, including a stale or
  /// empty one.
  V? peek(K key) {
    _promote(key);
    return _entries[key]?.value;
  }

  /// entry returns the full state for [key], or null when nothing was stored.
  ReadEntry<V>? entry(K key) {
    _promote(key);
    return _entries[key];
  }

  /// _promote moves a key to the most-recently-used position so eviction drops
  /// the least-recently-used entry. It does not notify.
  void _promote(K key) {
    final current = _entries.remove(key);
    if (current != null) _entries[key] = current;
  }

  /// isFresh reports whether [key] holds a ready, non-empty value younger than
  /// [freshFor].
  bool isFresh(K key) {
    if (freshFor == Duration.zero) return false;
    final current = _entries[key];
    if (current == null ||
        current.status != ReadStatus.ready ||
        current.value == null) {
      return false;
    }
    if (isEmpty?.call(current.value as V) ?? false) return false;
    final at = current.fetchedAt;
    return at != null && DateTime.now().difference(at) < freshFor;
  }

  /// ensure returns the cached value when it is fresh, otherwise loads it. It is
  /// the call a view makes on mount.
  Future<V> ensure(K key) {
    if (isFresh(key)) return Future<V>.value(_entries[key]!.value as V);
    return refresh(key);
  }

  /// refresh loads [key] now, returning the value. Concurrent calls for the same
  /// key share one request.
  Future<V> refresh(K key) {
    final pending = _pending[key];
    if (pending != null) return pending;
    _set(
      key,
      ReadEntry<V>(
        value: _entries[key]?.value,
        status: ReadStatus.loading,
      ),
    );
    final future = load(key).then((value) {
      _set(
        key,
        ReadEntry<V>(
          value: value,
          status: ReadStatus.ready,
          fetchedAt: DateTime.now(),
        ),
      );
      return value;
    }).catchError((Object error, StackTrace stack) {
      _set(
        key,
        ReadEntry<V>(
          value: _entries[key]?.value,
          status: ReadStatus.error,
          error: error,
        ),
      );
      return Error.throwWithStackTrace(error, stack);
    });
    _pending[key] = future;
    // The returned future carries the error to the caller; ignore the derived
    // completion future so a failure is not reported as unhandled.
    future.whenComplete(() => _pending.remove(key)).ignore();
    return future;
  }

  /// put stores a value from a live update (no fetch) and marks it ready.
  void put(K key, V value) {
    _set(
      key,
      ReadEntry<V>(
        value: value,
        status: ReadStatus.ready,
        fetchedAt: DateTime.now(),
      ),
    );
  }

  /// remove drops one key.
  void remove(K key) {
    if (_entries.remove(key) != null) _notify();
  }

  /// clear drops every key.
  void clear() {
    _entries.clear();
    _pending.clear();
    _notify();
  }

  void _set(K key, ReadEntry<V> entry) {
    // Re-insert to make it the most-recently-used entry for LRU eviction.
    _entries.remove(key);
    _entries[key] = entry;
    while (_entries.length > maxEntries) {
      _entries.remove(_entries.keys.first);
    }
    _notify();
  }

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _entries.clear();
    _pending.clear();
    super.dispose();
  }
}
