/// ScrollMemory remembers a list's scroll position per key across widget
/// remounts (channel/community switches), so reopening a view restores where the
/// reader left off. It is process-scoped and cleared with the other UI caches.
class ScrollMemory {
  ScrollMemory._();

  static final Map<String, ({double offset, bool atBottom})> _mem =
      <String, ({double offset, bool atBottom})>{};
  static const int _maxEntries = 128;

  /// get returns the remembered position for [key], or null.
  static ({double offset, bool atBottom})? get(String key) => _mem[key];

  static void put(String key, double offset, bool atBottom) {
    _mem.remove(key);
    _mem[key] = (offset: offset, atBottom: atBottom);
    while (_mem.length > _maxEntries) {
      _mem.remove(_mem.keys.first);
    }
  }

  static void clear() => _mem.clear();
}
