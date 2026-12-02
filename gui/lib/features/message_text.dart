import 'dart:math' as math;
import 'dart:typed_data';

import 'package:flutter/gestures.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';
import 'package:url_launcher/url_launcher.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/blossom_media.dart';
import 'package:concord/features/blossom_video.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/hex_pattern_placeholder.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/l10n/app_localizations.dart';

/// Matches http(s) URLs up to the first whitespace or enclosing bracket/quote.
final RegExp _urlPattern = RegExp(
  r'''https?://[^\s<>"'\u201c\u201d\u2018\u2019]+''',
  caseSensitive: false,
);

/// The CORD-05 §3 fragment alphabet: base64url with no padding. A fragment
/// ends at the first character outside this set, so prose or punctuation that
/// directly follows the URL (`…/invite/naddr#token」`, `…#tokenです`) is not
/// swallowed into the secret and the card still resolves.
const String _fragmentToken = r'[A-Za-z0-9_-]+';

/// Matches a shareable invite link: a URL ending in `/invite/<naddr>#<token>`.
final RegExp _inviteRefPattern = RegExp(
  'https?://[^\\s]*?/invite/naddr1[0-9a-z]+#$_fragmentToken',
  caseSensitive: false,
);

/// Matches a bare naddr token, optionally after `nostr:` and optionally
/// carrying a fragment (`naddr1...#...`). The negative lookbehind keeps it from
/// matching the naddr inside a URL, which [_naddrURLRefPattern] handles.
final RegExp _naddrRefPattern = RegExp(
  r'(?<![/\w])(?:nostr:)?(naddr1[0-9a-z]+(?:#' + _fragmentToken + r')?)',
  caseSensitive: false,
);

/// Matches an http(s) URL that carries an emoji-pack naddr somewhere in it
/// (for example `https://njump.me/naddr1...`). The capture group is the bare
/// naddr; the whole URL is the range the preview card replaces.
final RegExp _naddrURLRefPattern = RegExp(
  r'''https?://[^\s<>"'\u201c\u201d\u2018\u2019]*?(naddr1[0-9a-z]+(?:#''' +
      _fragmentToken +
      r')?)',
  caseSensitive: false,
);

/// Punctuation that is almost always sentence punctuation rather than part of
/// the URL when it sits at the very end. Includes the Japanese full-width
/// forms, since invite links are often wrapped in `「」` or followed by `。`.
const String _trailingPunctuation =
    '.,;:!?)]}\'"\u3001\u3002\uff0c\uff0e\uff1b\uff1a\uff01\uff1f'
    '\u300d\u300f\u3011\u3015\u3009\u300b\u201d\u2019';

/// Matches a NIP-30 custom emoji shortcode token (`:shortcode:`) in message
/// content. The capture group is the shortcode, looked up in the message's
/// emoji map.
final RegExp _emojiPattern = RegExp(r':([A-Za-z0-9_+-]+):');

/// Matches a profile mention: either the standard NIP-27/NIP-21 `nostr:` form
/// (`nostr:npub1...` / `nostr:nprofile1...`) or Vector's shorthand, a bare
/// `@npub1...` / `@nprofile1...`. The capture group is the NIP-19 code,
/// decoded by [decodeNip19Pubkey]. Event mentions (`nostr:note`/`nevent`) are
/// left alone.
final RegExp _mentionPattern = RegExp(
  r'(?<![/\w])(?:nostr:|@)(npub1[0-9a-z]+|nprofile1[0-9a-z]+)',
  caseSensitive: false,
);

/// isCustomEmojiOnly reports whether [content] is made up solely of NIP-30
/// custom-emoji shortcodes that [emojis] defines (plus whitespace), so the
/// renderer can draw them jumbo like a sticker. An undefined shortcode or any
/// other text makes it false.
bool isCustomEmojiOnly(String content, Map<String, String> emojis) {
  var cursor = 0;
  var sawEmoji = false;
  for (final match in _emojiPattern.allMatches(content)) {
    final url = emojis[match.group(1)];
    if (url == null || url.isEmpty) return false;
    if (content.substring(cursor, match.start).trim().isNotEmpty) return false;
    sawEmoji = true;
    cursor = match.end;
  }
  return sawEmoji && content.substring(cursor).trim().isEmpty;
}

/// shortenUrl renders [url] for display: the scheme is dropped, the host is
/// kept, and the whole path and query follow it. The fragment is left out: it
/// is data rather than a destination (an invite carries its decryption token
/// there), and it is usually long enough to swallow the readable part. The tail
/// is no longer truncated, so two links that differ only at the end stay
/// tellable apart.
///
/// Example: `https://example.com/bla/hoo?bla=foo` -> `example.com/bla/hoo?bla=foo`.
/// Non-http(s) URLs are returned unchanged.
String shortenUrl(String url) {
  final uri = Uri.tryParse(url);
  if (uri == null || uri.host.isEmpty) return url;
  final scheme = uri.scheme.toLowerCase();
  if (scheme != 'http' && scheme != 'https') return url;

  final buffer = StringBuffer(
    uri.hasPort ? '${uri.host}:${uri.port}' : uri.host,
  );
  var tail = uri.path;
  if (uri.hasQuery) tail = '$tail?${uri.query}';
  // The path's leading slash is implied by the host/label separator.
  if (tail.startsWith('/')) tail = tail.substring(1);
  if (tail.isEmpty) return buffer.toString();

  buffer.write('/');
  buffer.write(tail);
  return buffer.toString();
}

String _trimTrailingPunctuation(String url) {
  var end = url.length;
  while (end > 0 && _trailingPunctuation.contains(url[end - 1])) {
    end--;
  }
  return url.substring(0, end);
}

/// MessageReference is one Nostr reference found in a message body, with the
/// range it occupies so the renderer can hide the raw text once its card is
/// shown.
class MessageReference {
  const MessageReference({
    required this.ref,
    required this.start,
    required this.end,
  });

  final String ref;
  final int start;
  final int end;
}

/// messageReferences returns the unique Nostr references a message body
/// carries: shareable invite links (with their fragment token) and bare naddr
/// coordinates. An invite URL is reported whole (its fragment token is what
/// makes the bundle decryptable); a bare naddr keeps any fragment it carries.
List<String> messageReferences(String content) =>
    _referenceRanges(content).map((reference) => reference.ref).toList();

List<MessageReference> _referenceRanges(String content) {
  final out = <MessageReference>[];
  final seen = <String>{};
  final occupied = <({int start, int end})>[];
  bool overlaps(int start, int end) =>
      occupied.any((range) => start < range.end && end > range.start);

  for (final match in _inviteRefPattern.allMatches(content)) {
    final ref = _trimTrailingPunctuation(match.group(0)!);
    final end = match.start + ref.length;
    occupied.add((start: match.start, end: end));
    if (seen.add(ref)) {
      out.add(MessageReference(ref: ref, start: match.start, end: end));
    }
  }
  // A URL that carries a pack naddr becomes the card's anchor, but the engine
  // resolves the bare naddr, not the surrounding web URL.
  for (final match in _naddrURLRefPattern.allMatches(content)) {
    final url = _trimTrailingPunctuation(match.group(0)!);
    final end = match.start + url.length;
    if (overlaps(match.start, end)) continue;
    occupied.add((start: match.start, end: end));
    final ref = match.group(1)!;
    if (seen.add(ref)) {
      out.add(MessageReference(ref: ref, start: match.start, end: end));
    }
  }
  for (final match in _naddrRefPattern.allMatches(content)) {
    final full = _trimTrailingPunctuation(match.group(0)!);
    final end = match.start + full.length;
    if (overlaps(match.start, end)) continue;
    occupied.add((start: match.start, end: end));
    final ref = match.group(1)!;
    if (seen.add(ref)) {
      out.add(MessageReference(ref: ref, start: match.start, end: end));
    }
  }
  return out;
}

/// Opens a URL in the platform browser/app. Injectable via [MessageBody.onOpenUrl]
/// so tests never hit the platform channel.
Future<void> openExternalUrl(Uri uri) =>
    launchUrl(uri, mode: LaunchMode.externalApplication);

/// profileCacheRevision bumps whenever a profile-derived static cache
/// (reference previews, mention labels) is invalidated because the engine
/// refreshed some authors' kind-0 metadata in the background. A mounted
/// [MessageBody] listens to it and re-resolves names and reference cards.
final ValueNotifier<int> profileCacheRevision = ValueNotifier<int>(0);

/// ReferencePreviewCache remembers resolved reference previews (including
/// misses) so scrolling a card out of view and back does not re-fetch it or
/// flash an empty state (GUI-58).
class ReferencePreviewCache {
  ReferencePreviewCache._();

  static const Duration _retryAfter = Duration(seconds: 20);

  static final Map<String, Future<ReferencePreview?>> _futures =
      <String, Future<ReferencePreview?>>{};
  static final Map<String, ReferencePreview> _values =
      <String, ReferencePreview>{};
  static final Map<String, DateTime> _failedAt = <String, DateTime>{};

  /// peek returns an already-resolved preview synchronously, so a re-mounted
  /// card renders on the first frame instead of flashing empty.
  static ReferencePreview? peek(String ref) => _values[ref];

  /// resolve returns the cached preview future for [ref], starting a lookup
  /// through [resolver] on first use. A miss/error is remembered briefly so a
  /// rebuild retries it later but does not hammer the engine.
  static Future<ReferencePreview?> resolve(
    String ref,
    Future<ReferencePreview?> Function(String reference) resolver,
  ) {
    final failedAt = _failedAt[ref];
    if (failedAt != null && DateTime.now().difference(failedAt) < _retryAfter) {
      return Future<ReferencePreview?>.value();
    }
    return _futures.putIfAbsent(ref, () {
      final future = resolver(ref);
      future.then(
        (preview) {
          if (preview == null || preview.isEmpty) {
            _failedAt[ref] = DateTime.now();
            _futures.remove(ref);
          } else {
            _values[ref] = preview;
          }
        },
        onError: (_) {
          _failedAt[ref] = DateTime.now();
          _futures.remove(ref);
        },
      );
      return future;
    });
  }

  /// invalidate drops cached previews whose [ReferencePreview.author] is one of
  /// [pubkeys], so a background kind-0 refresh re-renders a profile or event
  /// card. It bumps [profileCacheRevision] when anything changed, so a mounted
  /// card re-resolves on the next frame.
  static bool invalidate(Iterable<String> pubkeys) {
    final keys = pubkeys.toSet();
    if (keys.isEmpty) return false;
    final stale = <String>[
      for (final entry in _values.entries)
        if (keys.contains(entry.value.author)) entry.key,
    ];
    if (stale.isEmpty) return false;
    for (final ref in stale) {
      _values.remove(ref);
      _futures.remove(ref);
      _failedAt.remove(ref);
    }
    profileCacheRevision.value++;
    return true;
  }

  /// clear drops every cached preview, for tests and logout.
  static void clear() {
    _futures.clear();
    _values.clear();
    _failedAt.clear();
  }
}

/// MentionLabelCache remembers the kind-0 display name resolved for a NIP-27
/// mentioned pubkey, so every message that mentions the same key renders the
/// same `@name` and only one profile lookup is made. A miss is remembered
/// briefly (like [ReferencePreviewCache]) so a rebuild does not hammer the
/// engine. Keyed by hex pubkey.
class MentionLabelCache {
  MentionLabelCache._();

  static const Duration _retryAfter = Duration(seconds: 30);

  static final Map<String, Future<String?>> _futures =
      <String, Future<String?>>{};
  static final Map<String, String> _labels = <String, String>{};
  static final Map<String, DateTime> _failedAt = <String, DateTime>{};

  /// peek returns an already-resolved label synchronously, so a re-mounted
  /// mention renders on the first frame instead of flashing the key fallback.
  static String? peek(String pubkey) => _labels[pubkey];

  /// resolve returns the cached future for a mentioned [pubkey], starting a
  /// lookup through [resolver] on first use. A miss/error is remembered
  /// briefly so a later rebuild retries but does not hammer the engine.
  static Future<String?> resolve(
    String pubkey,
    Future<String?> Function(String pubkey) resolver,
  ) {
    final resolved = _labels[pubkey];
    if (resolved != null) return Future<String?>.value(resolved);
    final failedAt = _failedAt[pubkey];
    if (failedAt != null && DateTime.now().difference(failedAt) < _retryAfter) {
      return Future<String?>.value();
    }
    return _futures.putIfAbsent(pubkey, () {
      final future = resolver(pubkey);
      future.then(
        (label) {
          if (label == null || label.isEmpty) {
            _failedAt[pubkey] = DateTime.now();
            _futures.remove(pubkey);
          } else {
            _labels[pubkey] = label;
          }
        },
        onError: (_) {
          _failedAt[pubkey] = DateTime.now();
          _futures.remove(pubkey);
        },
      );
      return future;
    });
  }

  /// invalidate drops the cached label for each of [pubkeys] (and any in-flight
  /// or failed lookup), so a background kind-0 refresh re-resolves the mention
  /// label. It bumps [profileCacheRevision] when anything changed.
  static bool invalidate(Iterable<String> pubkeys) {
    var changed = false;
    for (final pubkey in pubkeys) {
      if (_labels.remove(pubkey) != null) changed = true;
      if (_futures.remove(pubkey) != null) changed = true;
      if (_failedAt.remove(pubkey) != null) changed = true;
    }
    if (changed) profileCacheRevision.value++;
    return changed;
  }

  /// clear drops every cached label, for tests and logout.
  static void clear() {
    _futures.clear();
    _labels.clear();
    _failedAt.clear();
  }
}

/// MessageBody renders a chat message body, turning http(s) URLs into
/// shortened, tappable links (GUI-57) and rendering preview cards for Nostr
/// references (invite links, naddr) when [onResolveReference] is provided
/// (GUI-58). A reference whose card is shown has its raw link text hidden, so
/// an invite never appears twice. Profile mentions — the NIP-27 `nostr:npub1...`
/// form or Vector's `@npub1...` shorthand — render as `@name` when
/// [onResolveMention] resolves a kind-0 name, or `@<short npub>` otherwise.
///
/// Blossom image and video URLs render inline below the body. The raw URL is
/// hidden as soon as its inline block is shown — including while it loads — so
/// the same URL never appears twice; if the media cannot be fetched or played,
/// the shortened link is shown again so it stays reachable. Attachments carried
/// in NIP-92 `imeta` tags (content may be empty) are rendered from the parsed
/// [attachments]: encrypted Blossom media routes through the engine, so the
/// ciphertext never reaches the UI. A known `imeta` `dim` sizes the loading
/// placeholder to the space the media will occupy.
class MessageBody extends StatefulWidget {
  const MessageBody({
    super.key,
    required this.content,
    this.api,
    this.style,
    this.onOpenUrl,
    this.onResolveReference,
    this.onResolveMention,
    this.onOpenMention,
    this.onJoinInvite,
    this.isMember,
    this.onOpenCommunity,
    this.emojis = const <String, String>{},
    this.attachments = const <MediaAttachment>[],
    this.roleMentions = const <RoleMention>[],
    this.maxLines,
    this.overflow,
  });

  final String content;

  /// The engine facade. A NIP-51 emoji-pack preview needs it to read the
  /// account's favorites and toggle a pack's star; other bodies may omit it.
  final ConcordApi? api;
  final TextStyle? style;

  /// CORD-04 §8 role pings resolved by the engine. Their `@Name` tokens are
  /// highlighted with the role's colour; roles the reader does not hold are
  /// not reported here, so they stay plain text.
  final List<RoleMention> roleMentions;

  /// Overrides how a tapped link is opened. Defaults to [openExternalUrl].
  final Future<void> Function(Uri uri)? onOpenUrl;

  /// Resolves a message reference into a preview card. When null, references
  /// are left as plain text (no card).
  final Future<ReferencePreview?> Function(String reference)?
  onResolveReference;

  /// Resolves a NIP-27 mentioned pubkey (hex) into a kind-0 display name for
  /// the `@name` label. When null, or when the profile is missing, the mention
  /// renders as `@<short npub>`. Results are cached across messages.
  final Future<String?> Function(String pubkey)? onResolveMention;

  /// Opens the profile sheet for a NIP-27 mentioned pubkey (hex) when an
  /// `@name` token is tapped. When null, mentions render as plain, untappable
  /// text.
  final ValueChanged<String>? onOpenMention;

  /// Joins a community from an invite card. When null, invite cards show no
  /// join action.
  final Future<void> Function(String link)? onJoinInvite;

  /// Reports whether a community id is already joined, so an invite card shows
  /// Open instead of Join.
  final bool Function(String community)? isMember;

  /// Opens an already-joined community instead of joining it again.
  final Future<void> Function(String community)? onOpenCommunity;

  /// NIP-30 custom emojis the message defines for its own content, keyed by
  /// shortcode to image URL. A `:shortcode:` token present here renders as the
  /// image inline; an unknown token stays literal text.
  final Map<String, String> emojis;

  /// NIP-92 `imeta` attachments the message carries (Blossom media, possibly
  /// encrypted). Rendered as inline media blocks below the body.
  final List<MediaAttachment> attachments;

  /// Optional line cap for previews (a quote block); null shows the full body.
  final int? maxLines;

  /// How to overflow past [maxLines]; defaults to [TextOverflow.clip].
  final TextOverflow? overflow;

  @override
  State<MessageBody> createState() => _MessageBodyState();
}

class _MessageBodyState extends State<MessageBody> {
  final List<TapGestureRecognizer> _recognizers = [];
  List<MessageReference> _refs = const <MessageReference>[];
  final Map<String, ReferencePreview?> _resolved =
      <String, ReferencePreview?>{};
  // _mentionLabels maps a mentioned hex pubkey to its resolved kind-0 name. A
  // missing key means "no name yet", so the npub fallback is shown.
  Map<String, String> _mentionLabels = <String, String>{};
  // _imageUrls/_videoUrls are the Blossom media URLs found in the body, in
  // order.
  List<String> _imageUrls = const <String>[];
  List<String> _videoUrls = const <String>[];
  // _mediaUrls are the URLs whose inline media block represents them (body
  // image/video URLs plus image/video attachments). Their raw link is hidden
  // while loading and once rendered, so the same Blossom URL never shows twice.
  Set<String> _mediaUrls = const <String>{};
  // _failedMedia are renderable media URLs whose fetch/decode/playback failed.
  // The media could not be displayed, so its raw link is shown again.
  Set<String> _failedMedia = const <String>{};

  @override
  void initState() {
    super.initState();
    profileCacheRevision.addListener(_onProfileCacheChanged);
    _syncReferences();
    _syncMentions();
    _syncMedia();
  }

  @override
  void didUpdateWidget(covariant MessageBody oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.content != widget.content ||
        oldWidget.maxLines != widget.maxLines ||
        oldWidget.onResolveReference != widget.onResolveReference ||
        oldWidget.onResolveMention != widget.onResolveMention ||
        !_sameAttachments(oldWidget.attachments, widget.attachments)) {
      _syncReferences();
      _syncMentions();
      _syncMedia();
    }
  }

  /// _sameAttachments reports whether two attachment lists describe the same
  /// media. A message can be rebuilt with its attachments after the first frame
  /// (an optimistic message replaced by the relay copy), and [_syncMedia] must
  /// re-run then: a body URL that the new attachments cover would otherwise be
  /// rendered a second time as a bare (undecryptable) media block.
  static bool _sameAttachments(
    List<MediaAttachment> a,
    List<MediaAttachment> b,
  ) {
    if (identical(a, b)) return true;
    if (a.length != b.length) return false;
    for (var i = 0; i < a.length; i++) {
      final x = a[i];
      final y = b[i];
      if (x.url != y.url ||
          x.mime != y.mime ||
          x.dim != y.dim ||
          x.key != y.key ||
          x.nonce != y.nonce ||
          x.hash != y.hash) {
        return false;
      }
    }
    return true;
  }

  @override
  void dispose() {
    profileCacheRevision.removeListener(_onProfileCacheChanged);
    _disposeRecognizers();
    super.dispose();
  }

  /// _onProfileCacheChanged re-resolves reference cards and mention labels after
  /// the engine refreshed kind-0 metadata in the background and the static
  /// caches dropped the stale entries.
  void _onProfileCacheChanged() {
    if (!mounted) return;
    setState(() {
      _syncReferences();
      _syncMentions();
    });
  }

  void _syncReferences() {
    _refs = _referenceRanges(widget.content);
    _resolved.clear();
    final resolver = widget.onResolveReference;
    if (resolver == null) return;
    for (final reference in _refs) {
      if (_resolved.containsKey(reference.ref)) continue;
      final cached = ReferencePreviewCache.peek(reference.ref);
      if (cached != null) {
        _resolved[reference.ref] = cached;
        continue;
      }
      ReferencePreviewCache.resolve(reference.ref, resolver).then((preview) {
        if (!mounted) return;
        setState(() => _resolved[reference.ref] = preview);
      });
    }
  }

  /// _syncMentions collects the profile mentions in the body (`nostr:npub1...`
  /// or Vector's `@npub1...` shorthand) and resolves each one's kind-0 name.
  /// Labels already in [MentionLabelCache]
  /// are applied synchronously (even without a resolver, so a quote preview
  /// benefits from a name resolved elsewhere), and misses are requested when
  /// [MessageBody.onResolveMention] is provided.
  void _syncMentions() {
    _mentionLabels = <String, String>{};
    final resolver = widget.onResolveMention;
    for (final match in _mentionPattern.allMatches(widget.content)) {
      final pubkey = decodeNip19Pubkey(match.group(1)!);
      if (pubkey == null || _mentionLabels.containsKey(pubkey)) continue;
      final cached = MentionLabelCache.peek(pubkey);
      if (cached != null) {
        _mentionLabels[pubkey] = cached;
        continue;
      }
      if (resolver == null) continue;
      MentionLabelCache.resolve(pubkey, resolver).then((label) {
        if (!mounted || label == null || label.isEmpty) return;
        setState(
          () => _mentionLabels = <String, String>{
            ..._mentionLabels,
            pubkey: label,
          },
        );
      });
    }
  }

  /// _mentionLabel is the display name for a mentioned [pubkey]: its resolved
  /// profile name, or the shortened npub when no metadata is available.
  String _mentionLabel(String pubkey) =>
      _mentionLabels[pubkey] ?? shortNpub(pubkey);

  void _disposeRecognizers() {
    for (final recognizer in _recognizers) {
      recognizer.dispose();
    }
    _recognizers.clear();
  }

  /// _syncMedia collects the Blossom image/video URLs in the body and the
  /// attachment URLs that will render as media blocks. A capped preview (a
  /// quote with `maxLines`) shows no media, so the raw link stays. Audio is
  /// left as a link until its phase lands.
  void _syncMedia() {
    _failedMedia = const <String>{};
    if (widget.maxLines != null) {
      _imageUrls = const <String>[];
      _videoUrls = const <String>[];
      _mediaUrls = const <String>{};
      return;
    }
    final seen = <String>{};
    final images = <String>[];
    final videos = <String>[];
    // Every URL that gets an inline block, so its raw body link is hidden: a
    // body URL that is also a NIP-92 attachment renders from the attachment
    // (which carries its decryption key/nonce) and image/video attachments can
    // appear with no matching body URL at all.
    final rendered = <String>{};
    // A URL that is also a NIP-92 attachment is rendered from the attachment
    // (which carries its decryption key/nonce), so skip the body copy: it would
    // otherwise render the same media twice and, for an encrypted blob, fetch
    // the ciphertext without the key.
    final attached = <String>{
      for (final attachment in widget.attachments)
        if (!attachment.isEmpty) attachment.url,
    };
    for (final attachment in widget.attachments) {
      if (attachment.isEmpty) continue;
      switch (mediaKind(attachment.url, mime: attachment.mime)) {
        case BlossomMediaKind.image:
        case BlossomMediaKind.video:
          rendered.add(attachment.url);
        case BlossomMediaKind.audio:
        case null:
          break;
      }
    }
    for (final match in _urlPattern.allMatches(widget.content)) {
      final url = _trimTrailingPunctuation(match.group(0)!);
      if (url.isEmpty || !seen.add(url) || attached.contains(url)) continue;
      switch (mediaKind(url)) {
        case BlossomMediaKind.image:
          images.add(url);
          rendered.add(url);
        case BlossomMediaKind.video:
          videos.add(url);
          rendered.add(url);
        case BlossomMediaKind.audio:
        case null:
          break;
      }
    }
    _imageUrls = images;
    _videoUrls = videos;
    _mediaUrls = rendered;
  }

  /// _onMediaFailed shows the raw link of a media URL again: the block could not
  /// be displayed, so the URL is the only way left to reach it.
  void _onMediaFailed(String url) {
    if (!mounted || _failedMedia.contains(url)) return;
    setState(() => _failedMedia = <String>{..._failedMedia, url});
  }

  Future<void> _open(String url) async {
    final uri = Uri.tryParse(url);
    if (uri == null) return;
    final opener = widget.onOpenUrl;
    if (opener != null) {
      await opener(uri);
      return;
    }
    await openExternalUrl(uri);
  }

  List<InlineSpan> _buildSpans(TextStyle linkStyle) {
    // Hide the raw text of every reference whose card is now shown.
    final hidden = <({int start, int end})>[
      for (final reference in _refs)
        if (_resolved[reference.ref] != null)
          (start: reference.start, end: reference.end),
    ]..sort((a, b) => a.start.compareTo(b.start));

    final spans = <InlineSpan>[];
    // A mention reads as a distinct token: the link colour without the URL
    // underline (NIP-27). Role pings keep that colour (or the role's own).
    final mentionStyle = linkStyle.copyWith(decoration: TextDecoration.none);
    // A profile mention is tappable but deliberately quieter than a URL: it
    // takes the secondary text colour so a chat body does not read as a wall of
    // primary-coloured links. The gesture still opens the profile sheet.
    final profileMentionStyle = linkStyle.copyWith(
      color: Theme.of(context).colorScheme.onSurfaceVariant,
      decoration: TextDecoration.none,
    );
    // A body made up solely of custom emoji is drawn jumbo (twice the inline
    // edge length, four times the area), like a sticker. A capped preview (a
    // quote block) stays inline.
    final jumbo =
        widget.maxLines == null &&
        isCustomEmojiOnly(widget.content, widget.emojis);
    final emojiSize = (linkStyle.fontSize ?? 14) * 1.3 * (jumbo ? 2 : 1);

    // addPlain appends a run of non-reference text, substituting any NIP-30
    // custom emoji shortcode it defines with its inline image.
    // Role pings are text-bound by the engine: `@Name` must appear verbatim
    // beside the role tag. Build one regex for the resolved names (longest
    // first so a prefix name cannot shadow a longer one) and paint those
    // tokens with the role colour (CORD-04 §8).
    RegExp? rolePattern;
    if (widget.roleMentions.isNotEmpty) {
      final names =
          widget.roleMentions.map((r) => RegExp.escape(r.name)).toList()
            ..sort((a, b) => b.length.compareTo(a.length));
      rolePattern = RegExp(r'(?<![\w@])@(' + names.join('|') + r')(?!\w)');
    }

    void addPlain(String text) {
      if (text.isEmpty) return;
      final markers =
          <({int start, int end, String? emoji, RoleMention? role})>[];
      for (final match in _emojiPattern.allMatches(text)) {
        final url = widget.emojis[match.group(1)];
        if (url == null) continue;
        markers.add((
          start: match.start,
          end: match.end,
          emoji: match.group(1),
          role: null,
        ));
      }
      if (rolePattern != null) {
        for (final match in rolePattern.allMatches(text)) {
          final name = match.group(1)!;
          final role = widget.roleMentions.firstWhere((r) => r.name == name);
          markers.add((
            start: match.start,
            end: match.end,
            emoji: null,
            role: role,
          ));
        }
      }
      markers.sort((a, b) => a.start.compareTo(b.start));
      var cursor = 0;
      for (final marker in markers) {
        if (marker.start < cursor) continue;
        if (marker.start > cursor) {
          spans.add(TextSpan(text: text.substring(cursor, marker.start)));
        }
        if (marker.role != null) {
          final rgb = marker.role!.color & 0xFFFFFF;
          spans.add(
            TextSpan(
              text: '@${marker.role!.name}',
              style: rgb == 0
                  ? mentionStyle
                  : mentionStyle.copyWith(color: Color(0xFF000000 | rgb)),
            ),
          );
        } else {
          spans.add(
            WidgetSpan(
              alignment: PlaceholderAlignment.middle,
              child: CustomEmojiImage(
                shortcode: marker.emoji!,
                url: widget.emojis[marker.emoji!]!,
                size: emojiSize,
              ),
            ),
          );
        }
        cursor = marker.end;
      }
      if (cursor < text.length) {
        spans.add(TextSpan(text: text.substring(cursor)));
      }
    }

    // addText appends a run of text, linkifying any http(s) URL in it. A media
    // URL that has an inline block below the body is dropped here (even while
    // its bytes are still loading), so the URL and the media never show twice;
    // only a media URL whose fetch/playback failed keeps its link.
    void addText(String text) {
      if (text.isEmpty) return;
      var cursor = 0;
      for (final match in _urlPattern.allMatches(text)) {
        final url = _trimTrailingPunctuation(match.group(0)!);
        if (url.isEmpty) continue;
        if (match.start > cursor) {
          addPlain(text.substring(cursor, match.start));
        }
        if (_mediaUrls.contains(url) && !_failedMedia.contains(url)) {
          cursor = match.start + url.length;
          continue;
        }
        final recognizer = TapGestureRecognizer()..onTap = () => _open(url);
        _recognizers.add(recognizer);
        spans.add(
          TextSpan(
            text: shortenUrl(url),
            style: linkStyle,
            recognizer: recognizer,
          ),
        );
        cursor = match.start + url.length;
      }
      if (cursor < text.length) addPlain(text.substring(cursor));
    }

    // addSegment splits a non-reference segment on NIP-27 mentions, rendering
    // each as `@name`, then linkifies the runs between them.
    void addSegment(int start, int end) {
      if (start >= end) return;
      final segment = widget.content.substring(start, end);
      var cursor = 0;
      for (final match in _mentionPattern.allMatches(segment)) {
        final pubkey = decodeNip19Pubkey(match.group(1)!);
        // An undecodable code is left as literal text.
        if (pubkey == null) continue;
        if (match.start > cursor) {
          addText(segment.substring(cursor, match.start));
        }
        // A mention is tappable when the host wires [MessageBody.onOpenMention]:
        // the gesture opens the mentioned author's profile sheet.
        TapGestureRecognizer? mentionRecognizer;
        final onOpenMention = widget.onOpenMention;
        if (onOpenMention != null) {
          mentionRecognizer = TapGestureRecognizer()
            ..onTap = () => onOpenMention(pubkey);
          _recognizers.add(mentionRecognizer);
        }
        spans.add(
          TextSpan(
            text: '@${_mentionLabel(pubkey)}',
            style: profileMentionStyle,
            recognizer: mentionRecognizer,
          ),
        );
        cursor = match.end;
      }
      if (cursor < segment.length) addText(segment.substring(cursor));
    }

    var cursor = 0;
    for (final range in hidden) {
      if (range.start > cursor) addSegment(cursor, range.start);
      if (range.end > cursor) cursor = range.end;
    }
    if (cursor < widget.content.length)
      addSegment(cursor, widget.content.length);
    return spans;
  }

  @override
  Widget build(BuildContext context) {
    // Rebuild fresh recognizers each frame and dispose the previous set; the
    // old spans are replaced within the same frame.
    _disposeRecognizers();

    final baseStyle = widget.style ?? DefaultTextStyle.of(context).style;
    final linkColor = Theme.of(context).colorScheme.primary;
    final linkStyle = baseStyle.copyWith(
      color: linkColor,
      decoration: TextDecoration.underline,
      decorationColor: linkColor,
    );

    final cards = <Widget>[];
    for (final reference in _refs) {
      final preview = _resolved[reference.ref];
      if (preview == null || preview.isEmpty) continue;
      cards.add(
        Padding(
          padding: const EdgeInsets.only(bottom: 6),
          child: ReferenceCardView(
            preview: preview,
            reference: reference.ref,
            api: widget.api,
            onJoin: widget.onJoinInvite,
            joined: widget.isMember?.call(preview.community) ?? false,
            onOpen: widget.onOpenCommunity,
          ),
        ),
      );
    }

    final blocks = <Widget>[
      for (final url in _imageUrls)
        Padding(
          padding: const EdgeInsets.only(bottom: 6),
          child: BlossomImageView(
            media: MediaRef(url: url),
            onFailed: _onMediaFailed,
          ),
        ),
      for (final url in _videoUrls)
        Padding(
          padding: const EdgeInsets.only(bottom: 6),
          child: BlossomVideoView(
            media: MediaRef(url: url),
            onFailed: _onMediaFailed,
          ),
        ),
      for (final attachment in widget.attachments)
        switch (mediaKind(attachment.url, mime: attachment.mime)) {
          BlossomMediaKind.image => Padding(
            padding: const EdgeInsets.only(bottom: 6),
            child: BlossomImageView(
              media: attachment.ref,
              dim: attachment.dim,
              onFailed: _onMediaFailed,
            ),
          ),
          BlossomMediaKind.video => Padding(
            padding: const EdgeInsets.only(bottom: 6),
            child: BlossomVideoView(
              media: attachment.ref,
              mime: attachment.mime,
              dim: attachment.dim,
              onFailed: _onMediaFailed,
            ),
          ),
          BlossomMediaKind.audio || null => const SizedBox.shrink(),
        },
      ...cards,
    ];

    final text = Text.rich(
      TextSpan(children: _buildSpans(linkStyle)),
      style: baseStyle,
      maxLines: widget.maxLines,
      overflow: widget.overflow ?? TextOverflow.clip,
    );
    if (blocks.isEmpty) return text;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: [
        text,
        Padding(
          padding: const EdgeInsets.only(top: 6),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: blocks,
          ),
        ),
      ],
    );
  }
}

/// ReferenceCardView renders one message reference preview: an invite (with the
/// community icon and channel count), a profile, or a generic event. An invite
/// card can join the community (after a confirmation dialog) when [onJoin] and
/// [reference] are provided; an already-joined community shows Open and jumps
/// straight to it via [onOpen].
class ReferenceCardView extends StatelessWidget {
  const ReferenceCardView({
    super.key,
    required this.preview,
    this.reference,
    this.api,
    this.onJoin,
    this.joined = false,
    this.onOpen,
  });

  final ReferencePreview preview;

  /// The engine facade, used by an emoji-pack card to read and toggle the
  /// account's NIP-51 favorite.
  final ConcordApi? api;

  /// The raw invite link this card was resolved from, passed to [onJoin].
  final String? reference;

  /// Joins the community behind an invite link.
  final Future<void> Function(String link)? onJoin;

  /// Whether the invite's community is already joined; the action becomes
  /// Open instead of Join.
  final bool joined;

  /// Opens an already-joined community.
  final Future<void> Function(String community)? onOpen;

  bool get _expired =>
      preview.expiresAt != 0 &&
      DateTime.now().millisecondsSinceEpoch > preview.expiresAt;

  @override
  Widget build(BuildContext context) {
    if (preview.kind == ReferenceKind.emojiSet) {
      return EmojiPackCardView(preview: preview, api: api);
    }
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final (
      String title,
      String subtitle,
      String label,
    ) = switch (preview.kind) {
      ReferenceKind.invite => (
        preview.title.isNotEmpty
            ? preview.title
            : l.referenceEncryptedCommunity,
        _inviteSubtitle(l, preview),
        l.referenceInvite,
      ),
      ReferenceKind.profile => (
        preview.title.isNotEmpty ? preview.title : shortNpub(preview.author),
        preview.subtitle,
        l.referenceProfile,
      ),
      _ => (l.referenceNostrEvent, '', ''),
    };
    final isInvite = preview.kind == ReferenceKind.invite;
    final showOpen = isInvite && joined && onOpen != null;
    final showJoin = isInvite && !joined && reference != null && onJoin != null;
    return Container(
      key: Key('reference-card-${preview.kind.name}'),
      constraints: const BoxConstraints(maxWidth: 420),
      padding: const EdgeInsets.all(10),
      decoration: BoxDecoration(
        color: theme.colorScheme.surfaceContainerHighest,
        borderRadius: BorderRadius.circular(8),
        border: Border.all(color: theme.dividerColor),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          _ReferenceIcon(preview: preview),
          const SizedBox(width: 10),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              mainAxisSize: MainAxisSize.min,
              children: [
                if (label.isNotEmpty)
                  Text(
                    label.toUpperCase(),
                    style: theme.textTheme.labelSmall?.copyWith(
                      color: theme.colorScheme.onSurfaceVariant,
                      letterSpacing: 0.6,
                    ),
                  ),
                Text(
                  title,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.labelLarge?.copyWith(
                    fontWeight: FontWeight.bold,
                  ),
                ),
                if (subtitle.isNotEmpty)
                  Text(
                    subtitle,
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                    style: theme.textTheme.bodySmall,
                  ),
              ],
            ),
          ),
          if (showOpen) ...[
            const SizedBox(width: 8),
            FilledButton.tonal(
              key: const Key('reference-card-action'),
              onPressed: () => onOpen!(preview.community),
              child: Text(l.open),
            ),
          ] else if (showJoin) ...[
            const SizedBox(width: 8),
            FilledButton.tonal(
              key: const Key('reference-card-action'),
              onPressed: _expired ? null : () => _confirmJoin(context, title),
              child: Text(l.join),
            ),
          ],
        ],
      ),
    );
  }

  String _inviteSubtitle(AppLocalizations l, ReferencePreview preview) {
    if (_expired) return l.referenceExpired;
    if (preview.subtitle.isNotEmpty) return preview.subtitle;
    if (preview.channelCount > 0) {
      return l.referenceChannelCount(preview.channelCount);
    }
    return '';
  }

  Future<void> _confirmJoin(BuildContext context, String name) async {
    final l = AppLocalizations.of(context);
    final messenger = ScaffoldMessenger.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.joinInviteTitle),
        content: Text(l.joinInviteBody(name)),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.join),
          ),
        ],
      ),
    );
    if (confirmed != true || reference == null || onJoin == null) return;
    try {
      await onJoin!(reference!);
      messenger.showSnackBar(SnackBar(content: Text(l.joinedCommunity(name))));
    } catch (error) {
      messenger.showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.joinCommunity, '$error'))),
      );
    }
  }
}

class _ReferenceIcon extends StatelessWidget {
  const _ReferenceIcon({required this.preview});

  final ReferencePreview preview;

  static const double _size = 40;

  @override
  Widget build(BuildContext context) {
    final pointer = preview.icon;
    if (preview.kind == ReferenceKind.invite &&
        pointer != null &&
        !pointer.isEmpty) {
      return FutureBuilder(
        future: CommunityMediaCache.load(pointer),
        builder: (context, snapshot) {
          final bytes = snapshot.data;
          if (bytes == null) return _placeholder();
          return ClipRRect(
            borderRadius: BorderRadius.circular(_size * 0.25),
            child: Image.memory(
              bytes,
              width: _size,
              height: _size,
              fit: BoxFit.cover,
              gaplessPlayback: true,
              errorBuilder: (_, _, _) => _placeholder(),
            ),
          );
        },
      );
    }
    return _placeholder();
  }

  Widget _placeholder() {
    final seed = preview.kind == ReferenceKind.invite
        ? preview.community
        : preview.author;
    return HexPatternPlaceholder(
      seed: seed,
      size: _size,
      borderRadius: BorderRadius.circular(_size * 0.25),
    );
  }
}

/// EmojiPackCardView previews one NIP-51 kind-30030 emoji pack linked from a
/// message: its title, author, and emoji grid, with a star at the top-left that
/// adds or removes the pack's `a` pointer in the account's kind-10030 list.
class EmojiPackCardView extends StatefulWidget {
  const EmojiPackCardView({super.key, required this.preview, this.api});

  final ReferencePreview preview;

  /// The engine facade. Without it the card still previews but the star is
  /// inert (a quote or a screen that did not wire the API).
  final ConcordApi? api;

  @override
  State<EmojiPackCardView> createState() => _EmojiPackCardViewState();
}

class _EmojiPackCardViewState extends State<EmojiPackCardView> {
  static const int _previewLimit = 60;

  bool _favorite = false;
  bool _busy = false;

  @override
  void initState() {
    super.initState();
    _favorite = _currentFavorite;
    widget.api?.emojiFavoritesRevision.addListener(_onFavoritesChanged);
    _loadFavorite();
  }

  @override
  void didUpdateWidget(covariant EmojiPackCardView oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.api != widget.api) {
      oldWidget.api?.emojiFavoritesRevision.removeListener(_onFavoritesChanged);
      widget.api?.emojiFavoritesRevision.addListener(_onFavoritesChanged);
    }
    if (oldWidget.preview.emojiSetAddress != widget.preview.emojiSetAddress) {
      _favorite = _currentFavorite;
      _loadFavorite();
    }
  }

  @override
  void dispose() {
    widget.api?.emojiFavoritesRevision.removeListener(_onFavoritesChanged);
    super.dispose();
  }

  bool get _currentFavorite =>
      widget.api?.emojiFavoriteSets.contains(widget.preview.emojiSetAddress) ??
      false;

  void _onFavoritesChanged() {
    if (!mounted) return;
    setState(() => _favorite = _currentFavorite);
  }

  /// _loadFavorite populates the cached favorite set (one relay round-trip the
  /// first time) and repaints the star. A failure leaves the current state:
  /// the preview itself is still useful.
  Future<void> _loadFavorite() async {
    final api = widget.api;
    if (api == null) return;
    try {
      await api.emojiFavorites();
    } catch (_) {
      return;
    }
    if (!mounted) return;
    setState(() => _favorite = _currentFavorite);
  }

  Future<void> _toggle() async {
    final api = widget.api;
    final naddr = widget.preview.naddr;
    if (api == null || _busy || naddr.isEmpty) return;
    final next = !_favorite;
    setState(() {
      _busy = true;
      _favorite = next;
    });
    try {
      final result = await api.setEmojiPackFavorite(
        naddr: naddr,
        favorite: next,
        address: widget.preview.emojiSetAddress,
      );
      if (!mounted) return;
      setState(() => _favorite = result);
    } catch (error) {
      if (!mounted) return;
      setState(() => _favorite = !next);
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(
            l.actionFailed(next ? l.favorite : l.unfavorite, '$error'),
          ),
        ),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final muted = theme.colorScheme.onSurfaceVariant;
    final title = widget.preview.title.isNotEmpty
        ? widget.preview.title
        : widget.preview.emojiSetAddress;
    final entries = widget.preview.emojis.entries.toList();
    final shown = entries.take(_previewLimit).toList();
    final hidden = entries.length - shown.length;
    return Container(
      key: const Key('reference-card-emoji-set'),
      constraints: const BoxConstraints(maxWidth: 420),
      padding: const EdgeInsets.all(10),
      decoration: BoxDecoration(
        color: theme.colorScheme.surfaceContainerHighest,
        borderRadius: BorderRadius.circular(8),
        border: Border.all(color: theme.dividerColor),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Text(
                      l.referenceEmojiPack.toUpperCase(),
                      style: theme.textTheme.labelSmall?.copyWith(
                        color: muted,
                        letterSpacing: 0.6,
                      ),
                    ),
                    Text(
                      title,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelLarge?.copyWith(
                        fontWeight: FontWeight.bold,
                      ),
                    ),
                    if (widget.preview.author.isNotEmpty)
                      Text(
                        shortNpub(widget.preview.author),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelSmall?.copyWith(
                          color: muted,
                        ),
                      ),
                  ],
                ),
              ),
              const SizedBox(width: 6),
              IconButton(
                key: const Key('emoji-pack-star'),
                tooltip: _favorite ? l.unfavorite : l.favorite,
                onPressed:
                    _busy || widget.api == null || widget.preview.naddr.isEmpty
                    ? null
                    : _toggle,
                visualDensity: VisualDensity.compact,
                padding: EdgeInsets.zero,
                constraints: const BoxConstraints(minWidth: 28, minHeight: 28),
                icon: Icon(
                  _favorite ? Icons.star : Icons.star_border,
                  size: 20,
                  color: _favorite
                      ? theme.colorScheme.primary
                      : theme.colorScheme.onSurfaceVariant,
                ),
              ),
            ],
          ),
          const SizedBox(height: 8),
          Wrap(
            spacing: 6,
            runSpacing: 6,
            children: [
              for (final entry in shown)
                Tooltip(
                  message: ':${entry.key}:',
                  child: CustomEmojiImage(
                    shortcode: entry.key,
                    url: entry.value,
                    size: 28,
                  ),
                ),
            ],
          ),
          if (hidden > 0)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(
                '+$hidden',
                style: theme.textTheme.labelSmall?.copyWith(color: muted),
              ),
            ),
        ],
      ),
    );
  }
}

/// CustomEmojiImage renders one NIP-30 custom emoji inline in a message body.
/// It is sized to the surrounding line height; when the image cannot be loaded
/// the literal `:shortcode:` is shown instead, as NIP-30 requires.
class CustomEmojiImage extends StatelessWidget {
  const CustomEmojiImage({
    super.key,
    required this.shortcode,
    required this.url,
    required this.size,
  });

  /// The shortcode between the colons, used as the fallback text.
  final String shortcode;

  /// The emoji image URL.
  final String url;

  /// The square edge length, matched to the surrounding text size.
  final double size;

  @override
  Widget build(BuildContext context) {
    return SizedBox(
      width: size,
      height: size,
      child: Image.network(
        url,
        width: size,
        height: size,
        fit: BoxFit.contain,
        gaplessPlayback: true,
        excludeFromSemantics: true,
        errorBuilder: (context, error, stackTrace) =>
            Text(':$shortcode:', style: DefaultTextStyle.of(context).style),
      ),
    );
  }
}

/// BlossomImageView renders one inline Blossom image. The bytes are fetched
/// and, when the media is encrypted, decrypted by the Go worker through
/// [CommunityMediaCache], the same path community icons use, so the Dart UI
/// thread only decodes the result. The height is capped so a tall image does
/// not dominate the timeline. Tapping opens the in-app [BlossomLightbox] (an
/// encrypted blob cannot be opened in a browser). A known NIP-92 [dim] sizes
/// the loading placeholder to the space the image will occupy; on failure it
/// renders nothing and calls [onFailed] so the message body can show the raw
/// link again.
class BlossomImageView extends StatefulWidget {
  const BlossomImageView({
    super.key,
    required this.media,
    this.dim = '',
    this.onFailed,
  });

  /// The blob reference (url plus optional decryption key/nonce/hash).
  final MediaRef media;

  /// NIP-92 `dim` (`WxH`) when known, used to reserve the image's final
  /// footprint while it loads instead of a fixed-height placeholder.
  final String dim;

  /// Called once when the image bytes could not be fetched, so the body can
  /// show the raw link again.
  final ValueChanged<String>? onFailed;

  /// Maximum rendered height; the image keeps its aspect ratio below it.
  static const double maxHeight = 320;

  /// _unknownDimHeight reserves a fixed footprint when the sender declared no
  /// NIP-92 `dim`. The image is contained inside it, so its height never changes
  /// when the bytes arrive and the timeline above it cannot jump.
  static const double _unknownDimHeight = 200;

  @override
  State<BlossomImageView> createState() => _BlossomImageViewState();
}

class _BlossomImageViewState extends State<BlossomImageView> {
  late Future<Uint8List?> _bytes;
  bool _reportedFailure = false;

  @override
  void initState() {
    super.initState();
    _bytes = CommunityMediaCache.load(widget.media);
  }

  @override
  void didUpdateWidget(covariant BlossomImageView oldWidget) {
    super.didUpdateWidget(oldWidget);
    // The cache key covers url+key+nonce+hash, so an attachment that gains a
    // decryption key (same URL) must refetch instead of reusing ciphertext.
    if (oldWidget.media.url != widget.media.url ||
        oldWidget.media.key != widget.media.key ||
        oldWidget.media.nonce != widget.media.nonce ||
        oldWidget.media.hash != widget.media.hash) {
      _reportedFailure = false;
      _bytes = CommunityMediaCache.load(widget.media);
    }
  }

  /// _reportFailure tells the body once that the image cannot be displayed, so
  /// it restores the raw link. Deferred to after the frame because it is called
  /// from build.
  void _reportFailure() {
    if (_reportedFailure) return;
    _reportedFailure = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) widget.onFailed?.call(widget.media.url);
    });
  }

  @override
  Widget build(BuildContext context) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final size = _targetSize(constraints);
        return FutureBuilder<Uint8List?>(
          future: _bytes,
          builder: (context, snapshot) {
            if (snapshot.connectionState == ConnectionState.waiting) {
              return _placeholder(context, size);
            }
            final bytes = snapshot.data;
            if (snapshot.hasError || bytes == null || bytes.isEmpty) {
              _reportFailure();
              return const SizedBox.shrink();
            }
            // Both the placeholder and the loaded image use the same size, so
            // an attachment never changes the row's extent when its bytes
            // arrive.
            return SizedBox(
              width: size.width,
              height: size.height,
              child: ClipRRect(
                borderRadius: BorderRadius.circular(8),
                child: GestureDetector(
                  onTap: () => Navigator.of(context).push(
                    MaterialPageRoute<void>(
                      fullscreenDialog: true,
                      builder: (_) => BlossomLightbox(media: widget.media),
                    ),
                  ),
                  child: Image.memory(
                    bytes,
                    fit: BoxFit.contain,
                    // Decode at the display size instead of the full camera
                    // resolution: a 12MP photo otherwise blocks the UI thread
                    // (especially Web/WASM) while scrolling.
                    cacheWidth: _decodeWidth(context, size.width),
                    gaplessPlayback: true,
                    errorBuilder: (context, error, stackTrace) =>
                        const SizedBox.shrink(),
                  ),
                ),
              ),
            );
          },
        );
      },
    );
  }

  /// _targetSize is the footprint the image reserves in both states: its
  /// NIP-92 `dim` scaled into the chat column, or a fixed box when the sender
  /// declared none.
  Size _targetSize(BoxConstraints constraints) {
    final known = mediaDisplaySize(
      widget.dim,
      maxWidth: constraints.maxWidth,
      maxHeight: BlossomImageView.maxHeight,
    );
    if (known != null) return known;
    final width = constraints.maxWidth.isFinite && constraints.maxWidth > 0
        ? constraints.maxWidth
        : 240.0;
    return Size(width, BlossomImageView._unknownDimHeight);
  }

  /// _decodeWidth caps the decoded bitmap at the rendered width times the
  /// device pixel ratio (and a hard ceiling), which keeps memory bounded.
  int? _decodeWidth(BuildContext context, double width) {
    if (!width.isFinite || width <= 0) return null;
    final dpr = MediaQuery.devicePixelRatioOf(context);
    return (width * dpr).round().clamp(1, 1600).toInt();
  }

  /// _placeholder reserves [size] while the bytes load.
  Widget _placeholder(BuildContext context, Size size) {
    final decoration = BoxDecoration(
      color: Theme.of(context).colorScheme.surfaceContainerHighest,
      borderRadius: BorderRadius.circular(8),
    );
    return Container(
      width: size.width,
      height: size.height,
      decoration: decoration,
      alignment: Alignment.center,
      child: const SizedBox(
        height: 20,
        width: 20,
        child: CircularProgressIndicator(strokeWidth: 2),
      ),
    );
  }
}

/// BlossomLightbox shows one Blossom image enlarged in-app over a black
/// backdrop, with double-tap zoom. It reuses the bytes the inline thumbnail
/// already decoded ([CommunityMediaCache]), so an encrypted blob is displayed
/// decrypted and its ciphertext URL is never opened in a browser.
///
/// The first double tap zooms from the fitted view to a cover fill of the
/// viewport; a second double tap returns. While zoomed, dragging pans in both
/// axes and pinching zooms further, always clamped to the image's edges so the
/// black backdrop never shows through (see [_ZoomableLightboxImage]). The close
/// button or the Escape key dismisses the viewer.
class BlossomLightbox extends StatelessWidget {
  const BlossomLightbox({super.key, required this.media});

  final MediaRef media;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return CallbackShortcuts(
      // Escape closes the viewer like the close button. A PageRoute is not
      // barrier-dismissible, so Flutter's built-in Escape -> DismissIntent is
      // disabled inside a fullscreen page route (and therefore does nothing
      // here); the lightbox has to bind the key itself.
      bindings: <ShortcutActivator, VoidCallback>{
        const SingleActivator(LogicalKeyboardKey.escape): () =>
            Navigator.of(context).maybePop(),
      },
      // The Focus takes the route's focus on open, so the shortcut receives
      // the key before the close button has been tapped; a later stop on the
      // button still bubbles up through this subtree.
      child: Focus(
        autofocus: true,
        child: Scaffold(
          backgroundColor: Colors.black,
          body: Stack(
            children: [
              Positioned.fill(
                child: FutureBuilder<Uint8List?>(
                  future: CommunityMediaCache.load(media),
                  builder: (context, snapshot) {
                    if (snapshot.connectionState == ConnectionState.waiting) {
                      return const Center(child: CircularProgressIndicator());
                    }
                    final bytes = snapshot.data;
                    if (snapshot.hasError || bytes == null || bytes.isEmpty) {
                      return Center(
                        child: Text(
                          l.mediaUnavailable,
                          style: const TextStyle(color: Colors.white70),
                        ),
                      );
                    }
                    return _ZoomableLightboxImage(bytes: bytes);
                  },
                ),
              ),
              Positioned(
                top: MediaQuery.of(context).padding.top + 8,
                right: 8,
                child: IconButton(
                  key: const Key('media-lightbox-close'),
                  icon: const Icon(Icons.close, color: Colors.white),
                  tooltip: l.close,
                  onPressed: () => Navigator.of(context).maybePop(),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// _ZoomableLightboxImage owns the lightbox image's zoom state. The unzoomed
/// view is the image fitted (contain) inside the viewport; the zoomed view is a
/// cover fill, scaled by whatever it takes for the image to cover the viewport
/// and panned with [_offset].
///
/// [_scale] is relative to the fitted size, so 1 is the unzoomed view and
/// [_coverScale] is the smallest scale at which nothing outside the image is
/// visible. Panning is clamped by [_clampOffset] to the overflowing part of the
/// image on each axis, which is what keeps the backdrop hidden: on an axis with
/// no overflow the image cannot move at all. A released pan keeps its momentum
/// (a friction-decayed fling) and stops at the image's edge.
class _ZoomableLightboxImage extends StatefulWidget {
  const _ZoomableLightboxImage({required this.bytes});

  final Uint8List bytes;

  /// How far past the cover fill a pinch may zoom in, as a multiple of it.
  static const double maxZoom = 4;

  @override
  State<_ZoomableLightboxImage> createState() => _ZoomableLightboxImageState();
}

class _ZoomableLightboxImageState extends State<_ZoomableLightboxImage>
    with SingleTickerProviderStateMixin {
  /// The decoded pixel size, used to work out the fitted and cover sizes. The
  /// header is read asynchronously; until then the image is shown fitted.
  Size? _intrinsic;
  bool _zoomed = false;
  double _scale = 1;
  Offset _offset = Offset.zero;
  // _gestureScale is the scale when the current pinch/pan began, so
  // ScaleUpdateDetails.scale stays relative to the gesture's start.
  double _gestureScale = 1;
  // _doubleTapLocal is where the double tap landed, so the zoom can keep that
  // point in the middle of the viewport (as far as the pan clamp allows).
  Offset _doubleTapLocal = Offset.zero;
  // The last laid-out geometry, so the fling ticker can clamp without waiting
  // for a rebuild.
  Size _viewport = Size.zero;
  Size _fitted = Size.zero;

  /// The fling ticker advances [_offset] from [_flingVelocity] every frame.
  late final Ticker _flingTicker = createTicker(_onFlingTick);
  Offset _flingVelocity = Offset.zero;
  Duration? _lastFlingTick;

  /// Momentum decay: velocity falls as e^(-_flingFriction * seconds). A light
  /// friction keeps a swipe gliding for about a second, like a photo viewer.
  static const double _flingFriction = 3.0;

  /// Below this speed (logical pixels/second) a fling has finished.
  static const double _minFlingSpeed = 8.0;

  @override
  void initState() {
    super.initState();
    _readIntrinsicSize();
  }

  @override
  void dispose() {
    _flingTicker.dispose();
    super.dispose();
  }

  Future<void> _readIntrinsicSize() async {
    final size = await imageSizeFromBytes(widget.bytes);
    if (!mounted || size == null) return;
    setState(() => _intrinsic = size);
  }

  void _onDoubleTapDown(TapDownDetails details) {
    _doubleTapLocal = details.localPosition;
  }

  void _toggleZoom(Size viewport, Size fitted, double coverScale) {
    _stopFling();
    setState(() {
      if (_zoomed) {
        _zoomed = false;
        _scale = 1;
        _offset = Offset.zero;
        return;
      }
      _zoomed = true;
      _scale = coverScale;
      // The fitted box is centred, so the tapped point sits at
      // (viewport centre + pivot) at scale 1; scaling moves it to
      // centre + pivot * coverScale. Panning by -pivot * coverScale puts it
      // back under the centre. The clamp wins near an edge, which is the
      // closest the image can get.
      final pivot = _doubleTapLocal - viewport.center(Offset.zero);
      _offset = _clampOffset(-pivot * coverScale, coverScale, fitted, viewport);
    });
  }

  void _onScaleStart(ScaleStartDetails details) {
    _stopFling();
    final coverScale = _coverScale(_fitted, _viewport);
    _gestureScale = _zoomed ? math.max(_scale, coverScale) : 1;
  }

  void _onScaleUpdate(
    ScaleUpdateDetails details,
    Size viewport,
    Size fitted,
    double coverScale,
  ) {
    if (!_zoomed) return;
    final scale = (_gestureScale * details.scale)
        .clamp(coverScale, coverScale * _ZoomableLightboxImage.maxZoom)
        .toDouble();
    setState(() {
      _scale = scale;
      _offset = _clampOffset(
        _offset + details.focalPointDelta,
        scale,
        fitted,
        viewport,
      );
    });
  }

  /// _onScaleEnd starts a fling from the gesture's release velocity, so the
  /// image keeps gliding instead of stopping dead when the finger lifts.
  void _onScaleEnd(ScaleEndDetails details, double coverScale) {
    _stopFling();
    if (!_zoomed) return;
    final velocity = details.velocity.pixelsPerSecond;
    if (velocity.distance < _minFlingSpeed) return;
    _flingVelocity = velocity;
    _lastFlingTick = null;
    _flingTicker.start();
  }

  void _onFlingTick(Duration elapsed) {
    if (!_zoomed || _fitted.isEmpty || _viewport.isEmpty) {
      _stopFling();
      return;
    }
    final last = _lastFlingTick;
    // Cap dt so a stalled frame does not teleport the image.
    final dt = last == null
        ? 1 / 60
        : ((elapsed - last).inMicroseconds / 1e6).clamp(0.0, 0.05);
    _lastFlingTick = elapsed;
    final coverScale = _coverScale(_fitted, _viewport);
    final scale = math.max(_scale, coverScale);
    final next = _offset + _flingVelocity * dt;
    final clamped = _clampOffset(next, scale, _fitted, _viewport);
    // Hitting the image's edge kills that axis' momentum, like a wall; the
    // other axis keeps gliding.
    var velocity = _flingVelocity;
    if (clamped.dx != next.dx) velocity = Offset(0, velocity.dy);
    if (clamped.dy != next.dy) velocity = Offset(velocity.dx, 0);
    velocity = velocity * math.exp(-_flingFriction * dt);
    setState(() {
      _offset = clamped;
      _flingVelocity = velocity;
    });
    if (velocity.distance < _minFlingSpeed) _stopFling();
  }

  void _stopFling() {
    _flingVelocity = Offset.zero;
    _lastFlingTick = null;
    if (_flingTicker.isActive) _flingTicker.stop();
  }

  @override
  Widget build(BuildContext context) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final viewport = constraints.biggest;
        _viewport = viewport;
        final intrinsic = _intrinsic;
        if (intrinsic == null || viewport.isEmpty) {
          _fitted = Size.zero;
          return Center(
            child: Image.memory(
              widget.bytes,
              fit: BoxFit.contain,
              gaplessPlayback: true,
            ),
          );
        }
        final fitted = _containSize(intrinsic, viewport);
        _fitted = fitted;
        final coverScale = _coverScale(fitted, viewport);
        // Re-derive the displayed transform from the current viewport, so a
        // resize while zoomed cannot expose the backdrop or drop below cover.
        final scale = _zoomed ? math.max(_scale, coverScale) : 1.0;
        final offset = _zoomed
            ? _clampOffset(_offset, scale, fitted, viewport)
            : Offset.zero;
        return ClipRect(
          child: GestureDetector(
            behavior: HitTestBehavior.opaque,
            onDoubleTapDown: _onDoubleTapDown,
            onDoubleTap: () => _toggleZoom(viewport, fitted, coverScale),
            // Pan/pinch only do something while zoomed; the fitted view stays
            // still (there is no overflow to pan, and pinching would have to
            // jump straight to the cover minimum).
            onScaleStart: _zoomed ? _onScaleStart : null,
            onScaleUpdate: _zoomed
                ? (details) =>
                      _onScaleUpdate(details, viewport, fitted, coverScale)
                : null,
            onScaleEnd: _zoomed
                ? (details) => _onScaleEnd(details, coverScale)
                : null,
            child: Center(
              child: Transform(
                // The key exposes the two states to widget tests.
                key: Key(
                  _zoomed ? 'media-lightbox-zoom' : 'media-lightbox-fit',
                ),
                alignment: Alignment.center,
                transform: Matrix4.identity()
                  ..translateByDouble(offset.dx, offset.dy, 0, 1)
                  ..scaleByDouble(scale, scale, 1, 1),
                child: SizedBox(
                  width: fitted.width,
                  height: fitted.height,
                  child: Image.memory(
                    widget.bytes,
                    fit: BoxFit.fill,
                    gaplessPlayback: true,
                  ),
                ),
              ),
            ),
          ),
        );
      },
    );
  }

  /// _containSize is the size the image occupies in the unzoomed view: fitted
  /// inside [viewport] keeping its aspect ratio.
  static Size _containSize(Size image, Size viewport) {
    final factor = math.min(
      viewport.width / image.width,
      viewport.height / image.height,
    );
    return Size(image.width * factor, image.height * factor);
  }

  /// _coverScale is the scale (relative to [fitted]) at which the image covers
  /// [viewport] exactly on its tighter axis.
  static double _coverScale(Size fitted, Size viewport) {
    if (fitted.width <= 0 || fitted.height <= 0) return 1;
    return math.max(
      viewport.width / fitted.width,
      viewport.height / fitted.height,
    );
  }

  /// _clampOffset bounds a pan so the scaled image still covers [viewport]:
  /// each axis may move by at most half of its overflow. A more zoomed image
  /// has more overflow, so panning becomes free in both directions.
  static Offset _clampOffset(
    Offset offset,
    double scale,
    Size fitted,
    Size viewport,
  ) {
    double limit(double extent, double view) =>
        math.max(0, (extent * scale - view) / 2);
    final maxX = limit(fitted.width, viewport.width);
    final maxY = limit(fitted.height, viewport.height);
    return Offset(
      offset.dx.clamp(-maxX, maxX).toDouble(),
      offset.dy.clamp(-maxY, maxY).toDouble(),
    );
  }
}
