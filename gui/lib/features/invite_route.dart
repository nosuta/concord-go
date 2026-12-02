/// InviteRoute is a shareable invite URL parsed from the browser address bar:
/// `<base>/invite/<naddr>#<fragment>` (CORD-05 §2). The fragment is the
/// decryption token; it never leaves the browser.
class InviteRoute {
  const InviteRoute({required this.link, required this.returnPath});

  /// The full shareable link, including the fragment token, ready for
  /// `ConcordApi.joinLink` / `ConcordApi.resolveReference`.
  final String link;

  /// The path to restore after the route is handled, without a trailing
  /// fragment. A root deployment returns `/`; a Subpath deployment returns its
  /// prefix (for example `/app/`).
  final String returnPath;

  /// Matches a NIP-19 invite-bundle locator (`naddr` over lowercase bech32).
  static final RegExp _naddr = RegExp(r'^naddr1[0-9a-z]+$');

  /// parse returns the invite route carried by [uri], or null when the URL is
  /// not an invite route. It accepts any URL whose path contains
  /// `invite/<naddr>` followed by a non-empty fragment, so both a root
  /// deployment and a Subpath one work.
  ///
  /// It also repairs the legacy `<base>?#/invite/<naddr>#<token>` shape: when
  /// the base URL kept empty query/fragment markers, the browser treats
  /// everything after the first '#' as the fragment, so the route and the token
  /// both live in [Uri.fragment] (the second '#' is percent-encoded as `%23`).
  static InviteRoute? parse(Uri uri) {
    final direct = _fromSegments(uri, uri.pathSegments, uri.fragment);
    if (direct != null) return direct;
    if (uri.fragment.isEmpty) return null;
    final String decoded;
    try {
      decoded = Uri.decodeComponent(uri.fragment);
    } on ArgumentError {
      return null;
    }
    final hash = decoded.lastIndexOf('#');
    if (hash <= 0 || hash == decoded.length - 1) return null;
    final token = decoded.substring(hash + 1);
    final embedded = decoded.substring(0, hash);
    return _fromSegments(uri, embedded.split('/'), token);
  }

  /// _fromSegments finds `invite/<naddr>` in [segments] and builds the canonical
  /// link from [uri]'s origin, preserving any Subpath prefix.
  static InviteRoute? _fromSegments(
    Uri uri,
    List<String> segments,
    String token,
  ) {
    if (token.isEmpty) return null;
    for (var index = segments.length - 2; index >= 0; index--) {
      if (segments[index] != 'invite') continue;
      final locator = segments[index + 1];
      if (!_naddr.hasMatch(locator)) continue;
      final prefix = <String>[
        for (final segment in segments.sublist(0, index))
          if (segment.isNotEmpty) segment,
      ];
      final normalized = Uri(
        scheme: uri.scheme,
        userInfo: uri.userInfo,
        host: uri.host,
        port: uri.hasPort ? uri.port : null,
        pathSegments: <String>[...prefix, 'invite', locator],
        fragment: token,
      );
      final returnPath = prefix.isEmpty ? '/' : '/${prefix.join('/')}/';
      return InviteRoute(link: normalized.toString(), returnPath: returnPath);
    }
    return null;
  }
}
