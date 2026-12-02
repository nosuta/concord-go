import 'dart:async';

import 'package:flutter/foundation.dart' show mapEquals;
import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';

/// MentionInsert is the common shape of a composer suggestion: the name shown
/// after `@`, the text embedded on the wire, and an optional CORD-04 §8 role id
/// (a role ping is sent as a `role` tag, not as content).
abstract class MentionInsert {
  String get id;
  String get name;
  String get subtitle;
  String get uri;
  String? get roleId;

  /// emojiUrl is the NIP-30 image URL for a custom emoji suggestion, else null.
  String? get emojiUrl => null;
}

/// RoleMentionCandidate is a CORD-04 §8 role ping: the content still says
/// `@Name` (the engine checks that text binding), and [roleId] is sent as a
/// separate `role` tag.
class RoleMentionCandidate implements MentionInsert {
  const RoleMentionCandidate({required this.id, required this.name});

  @override
  final String id;

  @override
  final String name;

  @override
  String get subtitle => 'role';

  @override
  String get uri => '@$name';

  @override
  String? get roleId => id;

  @override
  String? get emojiUrl => null;
}

/// MentionCandidate is one member the composer can turn into an `@name`
/// mention: their hex pubkey and resolved kind-0 label (empty when the profile
/// is unknown). Matching and display both fall back to the shortened npub.
class MentionCandidate implements MentionInsert {
  const MentionCandidate({required this.pubkey, required this.label});

  final String pubkey;

  /// The kind-0 display name, or empty when the profile is unknown.
  final String label;

  @override
  String get id => pubkey;

  /// name is the label shown (and matched) for the mention, falling back to the
  /// shortened npub (GUI-52).
  @override
  String get name => label.isNotEmpty ? label : shortNpub(pubkey);

  @override
  String get subtitle => pubkey;

  /// uri is the NIP-27 token embedded in the message content.
  @override
  String get uri => 'nostr:${encodeNpub(pubkey)}';

  @override
  String? get roleId => null;

  @override
  String? get emojiUrl => null;
}

/// EmojiCandidate is one custom emoji from the account's NIP-51 favorites: the
/// composer inserts its `:shortcode:` token and the engine tags the message
/// with the corresponding NIP-30 definition.
class EmojiCandidate implements MentionInsert {
  const EmojiCandidate({
    required this.shortcode,
    required this.url,
    this.pack = '',
  });

  final String shortcode;
  final String url;

  /// The NIP-51 set title, or empty for a list-level definition.
  final String pack;

  @override
  String get id => shortcode;

  @override
  String get name => shortcode;

  @override
  String get subtitle => pack.isNotEmpty ? pack : 'custom emoji';

  @override
  String get uri => ':$shortcode:';

  @override
  String? get roleId => null;

  @override
  String? get emojiUrl => url;
}

/// _MentionToken is the hidden representation of one inserted mention: the
/// NIP-27 URI embedded at send time and the name shown while editing.
class _MentionToken {
  const _MentionToken({
    required this.uri,
    required this.name,
    this.roleId,
    this.emojiUrl,
  });

  final String uri;
  final String name;
  final String? roleId;

  /// The NIP-30 image URL when the token is a custom emoji.
  final String? emojiUrl;
}

/// MentionController is a [TextEditingController] whose text can hold invisible
/// mention tokens. Each inserted mention occupies exactly one private
/// non-character code unit, so caret/selection offsets stay 1:1 with the text
/// (a multi-character placeholder would desync editing); [buildTextSpan]
/// renders that code unit as `@name` and [wireContent] rewrites it to the
/// `nostr:...` URI when the message is sent (NIP-27, GUI-62).
class MentionController extends TextEditingController {
  MentionController({super.text});

  // Non-characters U+FDD0..U+FDEF: reserved forever, never valid in real text,
  // so an inserted sentinel cannot collide with what the user typed. At most 32
  // mentions fit in one message, which is ample.
  static const int _sentinelFirst = 0xFDD0;
  static const int _sentinelLast = 0xFDEF;

  final Map<int, _MentionToken> _tokens = <int, _MentionToken>{};

  @override
  void clear() {
    _tokens.clear();
    super.clear();
  }

  /// hasContent reports whether the field holds anything to send. A lone
  /// mention counts, even though its raw text is only a sentinel.
  bool get hasContent {
    for (final sentinel in _tokens.keys) {
      if (text.contains(String.fromCharCode(sentinel))) return true;
    }
    return text.trim().isNotEmpty;
  }

  /// wireContent is the message body to send: every mention sentinel rewritten
  /// to its `nostr:...` URI. Plain text is returned unchanged.
  String get wireContent {
    if (_tokens.isEmpty) return text;
    final buffer = StringBuffer();
    for (final rune in text.runes) {
      final token = _tokens[rune];
      if (token != null) {
        buffer.write(token.uri);
      } else {
        buffer.write(String.fromCharCode(rune));
      }
    }
    return buffer.toString();
  }

  /// roleMentions returns the ids of the role pings currently in the field.
  /// A role token that was deleted from the text no longer pings.
  List<String> get roleMentions {
    final ids = <String>{};
    for (final entry in _tokens.entries) {
      final roleId = entry.value.roleId;
      if (roleId != null && text.contains(String.fromCharCode(entry.key))) {
        ids.add(roleId);
      }
    }
    return ids.toList();
  }

  /// insertMention replaces the half-typed `@query` at [start, end) with a
  /// hidden token for [candidate] and places the caret after it, adding a
  /// trailing space when the next character is not already whitespace.
  void insertMention({
    required int start,
    required int end,
    required MentionInsert candidate,
  }) {
    if (start < 0 || end < start || end > text.length) return;
    final sentinel = _allocateSentinel();
    if (sentinel == null) return;
    _tokens[sentinel] = _MentionToken(
      uri: candidate.uri,
      name: candidate.name,
      roleId: candidate.roleId,
      emojiUrl: candidate.emojiUrl,
    );

    final before = text.substring(0, start);
    final after = text.substring(end);
    final sentinelChar = String.fromCharCode(sentinel);
    var inserted = sentinelChar;
    if (after.isEmpty || !_isWhitespace(after.codeUnitAt(0))) {
      inserted = '$sentinelChar ';
    }
    value = TextEditingValue(
      text: '$before$inserted$after',
      selection: TextSelection.collapsed(
        offset: before.length + inserted.length,
      ),
    );
  }

  /// insertText inserts [text] at the current selection (or at the end when
  /// there is none), adding a trailing space when the next character is not
  /// whitespace. It is the raw-text counterpart of [insertMention], used by the
  /// custom-emoji picker to place `:shortcode:` at the caret.
  void insertText(String text) {
    if (text.isEmpty) return;
    final value = this.value;
    final selection = value.selection;
    final hasSelection =
        selection.isValid &&
        selection.start >= 0 &&
        selection.end >= selection.start &&
        selection.end <= value.text.length;
    final start = hasSelection ? selection.start : value.text.length;
    final end = hasSelection ? selection.end : value.text.length;
    final after = value.text.substring(end);
    final inserted = (after.isEmpty || !_isWhitespace(after.codeUnitAt(0)))
        ? '$text '
        : text;
    this.value = TextEditingValue(
      text: value.text.replaceRange(start, end, inserted),
      selection: TextSelection.collapsed(offset: start + inserted.length),
    );
  }

  int? _allocateSentinel() {
    for (var code = _sentinelFirst; code <= _sentinelLast; code++) {
      if (!_tokens.containsKey(code)) return code;
    }
    return null;
  }

  static bool _isWhitespace(int unit) =>
      unit == 0x20 || unit == 0x09 || unit == 0x0a || unit == 0x0d;

  /// Matches a complete `:shortcode:` in editable text. The colon must not
  /// follow a word character or another colon (the same guard the `:query`
  /// picker uses), so a URL scheme never converts.
  static final RegExp _completeEmojiPattern = RegExp(
    r'(?<![\w:]):([A-Za-z0-9_+-]+):',
  );

  /// Matches a shortcode continuation (`ile:` in `:sm:ile:`) so a complete token
  /// that merely heads a longer sequence being typed is left alone.
  static final RegExp _shortcodeContinuation = RegExp(r'^[A-Za-z0-9_+-]+:');

  /// previewCustomEmojis rewrites every complete `:shortcode:` whose shortcode
  /// is in [urls] (shortcode → image URL) into a hidden emoji token, so the
  /// field shows the emoji image while the message still sends the literal
  /// token (NIP-30). Returns true when the text changed.
  ///
  /// Only the rendering changes: a token is one code unit, like a mention
  /// sentinel, so caret and selection offsets stay 1:1 with the text and
  /// [buildTextSpan] supplies the image.
  bool previewCustomEmojis(Map<String, String> urls) {
    if (urls.isEmpty) return false;
    final text = this.text;
    if (!text.contains(':')) return false;
    // An IME composition owns its range until it commits; rewriting the text
    // under it would cancel or duplicate what the user is still composing.
    if (value.composing.isValid && !value.composing.isCollapsed) return false;

    final matches = <RegExpMatch>[];
    for (final match in _completeEmojiPattern.allMatches(text)) {
      final shortcode = match.group(1)!;
      if (!urls.containsKey(shortcode)) continue;
      // `:sm:ile:` is someone still typing `:smile:`, not a finished `:sm:`.
      if (_shortcodeContinuation.hasMatch(text.substring(match.end))) continue;
      // Likewise `:sm:` right after the colon, while a longer favorite shares
      // the prefix: the next keystrokes may still extend it.
      if (match.end == text.length && _hasLongerPrefix(shortcode, urls)) {
        continue;
      }
      matches.add(match);
    }
    if (matches.isEmpty) return false;

    final buffer = StringBuffer();
    final converted = <({int start, int end, int newStart})>[];
    var cursor = 0;
    var shift = 0;
    for (final match in matches) {
      final sentinel = _allocateSentinel();
      if (sentinel == null) break;
      final shortcode = match.group(1)!;
      _tokens[sentinel] = _MentionToken(
        uri: ':$shortcode:',
        name: shortcode,
        emojiUrl: urls[shortcode],
      );
      buffer.write(text.substring(cursor, match.start));
      buffer.writeCharCode(sentinel);
      converted.add((
        start: match.start,
        end: match.end,
        newStart: match.start + shift,
      ));
      shift -= match.end - match.start - 1;
      cursor = match.end;
    }
    if (converted.isEmpty) return false;
    buffer.write(text.substring(cursor));
    final newText = buffer.toString();

    // mapOffset carries an editing offset across the rewrite: an offset after a
    // token moves left by the characters the token replaced, and one inside a
    // token lands just after its replacement.
    int mapOffset(int offset) {
      var out = offset;
      for (final span in converted) {
        if (span.end <= offset) {
          out -= span.end - span.start - 1;
        } else if (span.start < offset) {
          return span.newStart + 1;
        } else {
          break;
        }
      }
      return out < 0 ? 0 : (out > newText.length ? newText.length : out);
    }

    final selection = value.selection;
    value = TextEditingValue(
      text: newText,
      selection: selection.isValid
          ? TextSelection(
              baseOffset: mapOffset(selection.baseOffset),
              extentOffset: mapOffset(selection.extentOffset),
              affinity: selection.affinity,
              isDirectional: selection.isDirectional,
            )
          : selection,
    );
    return true;
  }

  /// _hasLongerPrefix reports whether [urls] holds a favorite whose shortcode
  /// starts with [shortcode], which makes the typed token ambiguous.
  static bool _hasLongerPrefix(String shortcode, Map<String, String> urls) {
    for (final key in urls.keys) {
      if (key.length > shortcode.length && key.startsWith(shortcode)) {
        return true;
      }
    }
    return false;
  }

  @override
  TextSpan buildTextSpan({
    required BuildContext context,
    TextStyle? style,
    required bool withComposing,
  }) {
    final hasSentinels = _tokens.keys.any(
      (sentinel) => text.contains(String.fromCharCode(sentinel)),
    );
    if (!hasSentinels) {
      return super.buildTextSpan(
        context: context,
        style: style,
        withComposing: withComposing,
      );
    }
    if (!withComposing || !value.composing.isValid) {
      return TextSpan(style: style, children: _spans(value.text, style));
    }
    final composingStyle = style?.merge(
      const TextStyle(decoration: TextDecoration.underline),
    );
    return TextSpan(
      style: style,
      children: <TextSpan>[
        TextSpan(
          children: _spans(value.composing.textBefore(value.text), style),
        ),
        TextSpan(
          style: composingStyle,
          children: _spans(value.composing.textInside(value.text), style),
        ),
        TextSpan(
          children: _spans(value.composing.textAfter(value.text), style),
        ),
      ],
    );
  }

  List<InlineSpan> _spans(String text, TextStyle? style) {
    final spans = <InlineSpan>[];
    var cursor = 0;
    for (var i = 0; i < text.length; i++) {
      final token = _tokens[text.codeUnitAt(i)];
      if (token == null) continue;
      if (i > cursor) spans.add(TextSpan(text: text.substring(cursor, i)));
      spans.add(
        WidgetSpan(
          alignment: PlaceholderAlignment.middle,
          child: token.emojiUrl != null
              ? CustomEmojiImage(
                  shortcode: token.name,
                  url: token.emojiUrl!,
                  // Match a message body: the emoji sits a little larger than
                  // the surrounding text so it reads as an image, not a glyph.
                  size: (style?.fontSize ?? 14) * 1.3,
                )
              : _MentionChip(name: token.name, style: style),
        ),
      );
      cursor = i + 1;
    }
    if (cursor < text.length) {
      spans.add(TextSpan(text: text.substring(cursor)));
    }
    return spans;
  }
}

/// _MentionChip is the inline `@name` shown in the input in place of a hidden
/// mention token.
class _MentionChip extends StatelessWidget {
  const _MentionChip({required this.name, this.style});

  final String name;

  /// The field's text style, so the chip matches the surrounding text size.
  final TextStyle? style;

  @override
  Widget build(BuildContext context) {
    final base = style ?? DefaultTextStyle.of(context).style;
    return Text(
      '@$name',
      style: base.copyWith(color: Theme.of(context).colorScheme.primary),
    );
  }
}

/// MentionField is a chat input that autocompletes `@` mentions (GUI-62):
/// typing `@` followed by part of a member's name (or shortened npub) shows a
/// candidate list; picking one inserts the member's `nostr:npub1...` URI into
/// the message content while the field shows `@name`. The engine searches the
/// whole community memberlist by kind-0 name or npub (GUI-62 engine index), so
/// the client no longer downloads a fixed member window; the display name comes
/// from kind-0 metadata, with the shortened npub as the fallback.
class MentionField extends StatefulWidget {
  const MentionField({
    super.key,
    required this.controller,
    required this.focusNode,
    required this.api,
    required this.community,
    this.fieldKey,
    this.minLines = 1,
    this.maxLines,
    this.keyboardType,
    this.textInputAction,
    this.decoration,
    this.onSubmitted,
  });

  final MentionController controller;
  final FocusNode focusNode;
  final ConcordApi api;
  final String community;

  /// Key put on the inner [TextField] so tests can target the editable field.
  final Key? fieldKey;

  final int minLines;
  final int? maxLines;
  final TextInputType? keyboardType;
  final TextInputAction? textInputAction;
  final InputDecoration? decoration;
  final ValueChanged<String>? onSubmitted;

  /// Maximum number of suggestions shown at once.
  static const int maxSuggestions = 8;

  @override
  State<MentionField> createState() => _MentionFieldState();
}

class _MentionFieldState extends State<MentionField> {
  /// Matches a half-typed `@query` at the end of the text before the caret. The
  /// `@` must not follow a word character, so an email address never triggers.
  static final RegExp _queryPattern = RegExp(r'(?<![\w@])@([^@\s]*)$');

  /// Matches a half-typed custom-emoji `:query` before the caret. The colon
  /// must not follow a word character or another colon, so a URL scheme or a
  /// completed `:shortcode:` never triggers. An empty query is allowed: a lone
  /// colon opens the favorites list as a picker.
  static final RegExp _emojiQueryPattern = RegExp(
    r'(?<![\w:]):([A-Za-z0-9_+-]*)$',
  );

  /// Debounce so a burst of keystrokes makes one engine search, not one each.
  static const Duration _debounce = Duration(milliseconds: 120);

  List<MentionInsert> _suggestions = const <MentionInsert>[];
  int _matchStart = -1;
  bool _applying = false;
  Timer? _timer;
  int _requestId = 0;

  /// Custom-emoji definitions (shortcode → image URL) the field previews while
  /// typing. Loaded from the account's NIP-51 list, which the API caches, so a
  /// fresh composer costs no relay round-trip.
  Map<String, String> _emojiUrls = const <String, String>{};

  @override
  void initState() {
    super.initState();
    widget.controller.addListener(_onChanged);
    widget.api.emojiFavoritesRevision.addListener(_loadEmojiUrls);
    _loadEmojiUrls();
  }

  @override
  void didUpdateWidget(covariant MentionField oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.controller != widget.controller) {
      oldWidget.controller.removeListener(_onChanged);
      widget.controller.addListener(_onChanged);
    }
    if (oldWidget.api != widget.api) {
      oldWidget.api.emojiFavoritesRevision.removeListener(_loadEmojiUrls);
      widget.api.emojiFavoritesRevision.addListener(_loadEmojiUrls);
      _emojiUrls = const <String, String>{};
      _loadEmojiUrls();
    }
    if (oldWidget.community != widget.community) {
      _invalidateSearch();
      _suggestions = const <MentionInsert>[];
      _matchStart = -1;
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    widget.controller.removeListener(_onChanged);
    widget.api.emojiFavoritesRevision.removeListener(_loadEmojiUrls);
    super.dispose();
  }

  /// _loadEmojiUrls caches the account's custom-emoji definitions so a typed
  /// `:shortcode:` can be resolved synchronously on every keystroke; a failed
  /// lookup is advisory and leaves the tokens as literal text.
  Future<void> _loadEmojiUrls() async {
    final api = widget.api;
    final List<EmojiFavorite> favorites;
    try {
      favorites = await api.emojiFavorites();
    } catch (_) {
      return;
    }
    if (!mounted || api != widget.api) return;
    final urls = <String, String>{
      for (final favorite in favorites) favorite.shortcode: favorite.url,
    };
    if (mapEquals(urls, _emojiUrls)) return;
    _emojiUrls = urls;
    // Convert tokens typed (or pasted) before the definitions arrived.
    _previewEmojis();
  }

  /// _previewEmojis turns complete `:shortcode:` text into emoji tokens so the
  /// field draws the images. Returns true when the text was rewritten; the
  /// controller notification that rewrite raises is dropped because there is no
  /// suggestion to show for a finished token.
  bool _previewEmojis() {
    if (_emojiUrls.isEmpty) return false;
    _applying = true;
    final changed = widget.controller.previewCustomEmojis(_emojiUrls);
    _applying = false;
    if (!changed) return false;
    _invalidateSearch();
    if (_matchStart != -1 || _suggestions.isNotEmpty) {
      setState(() {
        _matchStart = -1;
        _suggestions = const <MentionInsert>[];
      });
    }
    return true;
  }

  /// _invalidateSearch cancels a pending debounce and drops any in-flight
  /// result, so a superseded query never overwrites a newer one.
  void _invalidateSearch() {
    _timer?.cancel();
    _requestId++;
  }

  void _onChanged() {
    if (_applying) return;
    // A completed `:shortcode:` becomes an inline emoji image; that rewrite's
    // own notification re-enters here while _applying is set and is dropped.
    if (_previewEmojis()) return;
    final text = widget.controller.text;
    final caret = widget.controller.selection.extentOffset;
    final mention = _activeMention(text, caret);
    final emoji = mention == null ? _activeEmoji(text, caret) : null;
    if (mention == null && emoji == null) {
      _invalidateSearch();
      if (_matchStart != -1 || _suggestions.isNotEmpty) {
        setState(() {
          _matchStart = -1;
          _suggestions = const <MentionInsert>[];
        });
      }
      return;
    }
    _matchStart = (mention ?? emoji)!.start;
    final id = ++_requestId;
    _timer?.cancel();
    _timer = Timer(_debounce, () {
      if (mention != null) {
        _search(mention.text, id);
      } else {
        _searchEmoji(emoji!.text, id);
      }
    });
  }

  /// _activeMention returns the partly-typed mention before the caret, or null
  /// when the caret is not in an `@query` token. The query must be non-empty so
  /// a lone `@` does not pop the list.
  ({int start, String text})? _activeMention(String text, int caret) {
    if (caret < 0 || caret > text.length) return null;
    final match = _queryPattern.firstMatch(text.substring(0, caret));
    if (match == null) return null;
    final query = match.group(1)!;
    if (query.isEmpty) return null;
    return (start: match.start, text: query);
  }

  /// _activeEmoji returns the partly-typed `:shortcode` before the caret, or
  /// null. A lone colon yields an empty query, which shows the top favorites.
  ({int start, String text})? _activeEmoji(String text, int caret) {
    if (caret < 0 || caret > text.length) return null;
    final match = _emojiQueryPattern.firstMatch(text.substring(0, caret));
    if (match == null) return null;
    return (start: match.start, text: match.group(1)!);
  }

  /// _searchEmoji filters the account's NIP-51 emoji favorites by shortcode.
  /// The favorites are cached by the API, so opening the list repeatedly costs
  /// no relay round-trip. Prefix matches rank before substring matches.
  Future<void> _searchEmoji(String query, int id) async {
    final List<EmojiFavorite> favorites;
    try {
      favorites = await widget.api.emojiFavorites();
    } catch (_) {
      return;
    }
    if (!mounted || id != _requestId) return;
    final q = query.toLowerCase();
    final matches = <EmojiCandidate>[
      for (final emoji in favorites)
        if (q.isEmpty || emoji.shortcode.toLowerCase().contains(q))
          EmojiCandidate(
            shortcode: emoji.shortcode,
            url: emoji.url,
            pack: emoji.pack,
          ),
    ];
    matches.sort((a, b) {
      final aShort = a.shortcode.toLowerCase();
      final bShort = b.shortcode.toLowerCase();
      final aPrefix = aShort.startsWith(q);
      final bPrefix = bShort.startsWith(q);
      if (aPrefix != bPrefix) return aPrefix ? -1 : 1;
      return aShort.compareTo(bShort);
    });
    setState(() {
      _suggestions = matches.take(MentionField.maxSuggestions).toList();
    });
  }

  /// _search asks the engine for members matching [query] by display name or
  /// shortened npub (GUI-62), then resolves their kind-0 labels for display.
  /// The engine ranks name-prefix matches first and searches the whole
  /// memberlist, so no client-side member cap applies. A newer keystroke
  /// supersedes an in-flight search via [_requestId].
  Future<void> _search(String query, int id) async {
    final community = widget.community;
    final List<Member> members;
    try {
      final page = await widget.api.listMemberPage(
        community: community,
        query: query,
        limit: MentionField.maxSuggestions,
      );
      members = page.members;
    } catch (_) {
      return;
    }
    if (!mounted || id != _requestId || community != widget.community) return;
    if (members.isEmpty) {
      // Roles are CORD-04 §8 ping targets; the engine still decides who is
      // actually notified from the role's standing and mentionable bit.
      final roles = await _matchingRoles(query);
      setState(() => _suggestions = roles);
      return;
    }
    Map<String, Profile> profiles = const <String, Profile>{};
    try {
      profiles = await widget.api.profiles(
        community: community,
        pubkeys: <String>[for (final member in members) member.pubkey],
      );
    } catch (_) {
      // Labels are advisory; the npub fallback still renders.
    }
    if (!mounted || id != _requestId) return;
    final roles = await _matchingRoles(query);
    if (!mounted || id != _requestId) return;
    setState(() {
      _suggestions = <MentionInsert>[
        ...roles,
        for (final member in members)
          MentionCandidate(
            pubkey: member.pubkey,
            label: profiles[member.pubkey]?.label ?? '',
          ),
      ];
    });
  }

  /// _matchingRoles returns Roles whose name matches the query. A failure is
  /// advisory: member suggestions still work without role pings.
  Future<List<RoleMentionCandidate>> _matchingRoles(String query) async {
    try {
      final roles = await widget.api.roles(widget.community);
      final q = query.toLowerCase();
      return <RoleMentionCandidate>[
        for (final role in roles)
          if (role.name.isNotEmpty &&
              !role.deleted &&
              role.name.toLowerCase().contains(q))
            RoleMentionCandidate(id: role.id, name: role.name),
      ];
    } catch (_) {
      return const <RoleMentionCandidate>[];
    }
  }

  void _select(MentionInsert candidate) {
    final caret = widget.controller.selection.extentOffset;
    if (_matchStart < 0 || caret < _matchStart) return;
    _invalidateSearch();
    _applying = true;
    widget.controller.insertMention(
      start: _matchStart,
      end: caret,
      candidate: candidate,
    );
    _applying = false;
    setState(() {
      _matchStart = -1;
      _suggestions = const <MentionInsert>[];
    });
    widget.focusNode.requestFocus();
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    // The field and its suggestion list share one tap region so picking a
    // suggestion is not an "outside" tap (which would close the keyboard
    // before the tap lands). A real tap elsewhere dismisses the field; the
    // platform default only does that for pointer platforms, leaving the
    // keyboard up on Android/iOS after tapping the timeline.
    return KeyboardDismissOnTapOutside(
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (_suggestions.isNotEmpty) _suggestionList(theme),
          TextField(
            key: widget.fieldKey,
            controller: widget.controller,
            focusNode: widget.focusNode,
            minLines: widget.minLines,
            maxLines: widget.maxLines,
            keyboardType: widget.keyboardType,
            textInputAction: widget.textInputAction,
            decoration: widget.decoration,
            onSubmitted: widget.onSubmitted,
          ),
        ],
      ),
    );
  }

  Widget _suggestionList(ThemeData theme) {
    // A Material (not a plain DecoratedBox) so each ListTile's ink splash and
    // background paint above the panel instead of being hidden by it.
    return Padding(
      padding: const EdgeInsets.only(bottom: 4),
      child: Material(
        key: const Key('mention-suggestions'),
        color: theme.colorScheme.surfaceContainerHighest,
        elevation: 0,
        clipBehavior: Clip.antiAlias,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(8),
          side: BorderSide(color: theme.dividerColor),
        ),
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxHeight: 240),
          child: ListView.builder(
            shrinkWrap: true,
            padding: EdgeInsets.zero,
            itemCount: _suggestions.length,
            itemBuilder: (context, index) {
              final candidate = _suggestions[index];
              return ListTile(
                key: Key('mention-suggestion-${candidate.id}'),
                dense: true,
                leading: candidate.emojiUrl != null
                    ? CustomEmojiImage(
                        shortcode: candidate.name,
                        url: candidate.emojiUrl!,
                        size: 18,
                      )
                    : Icon(
                        candidate.roleId != null
                            ? Icons.groups_outlined
                            : Icons.person_outline,
                        size: 18,
                      ),
                title: Text(
                  candidate.emojiUrl != null
                      ? ':${candidate.name}:'
                      : candidate.name,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                ),
                subtitle: Text(
                  candidate.subtitle,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: theme.colorScheme.onSurfaceVariant,
                  ),
                ),
                onTap: () => _select(candidate),
              );
            },
          ),
        ),
      ),
    );
  }
}
