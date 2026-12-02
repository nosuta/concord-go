/// Web implementation of the URL-route helpers: the document base URL for
/// minting share links, and history replacement after an invite route is
/// handled.
library;

import 'package:web/web.dart' as web;

/// appBaseUrl returns the document base URL without a trailing slash, so an
/// invite link is `<base>/invite/<naddr>#<fragment>`. It honours the
/// `<base href>` element Flutter writes (a Subpath deployment sets it to the
/// deployment prefix); without one it falls back to the page origin.
///
/// The base is rebuilt from scheme/host/port/path only. `Uri.replace(query:
/// '', fragment: '')` leaves empty `?`/`#` markers behind, which would turn the
/// minted link into `<base>?#/invite/...`; the browser then treats everything
/// after that first `#` as the fragment, so the route never reaches the app.
String appBaseUrl() {
  final href = web.document.querySelector('base')?.getAttribute('href')?.trim();
  if (href == null || href.isEmpty) {
    // Flutter always writes a <base>; without one, never derive a base from the
    // current path (which may itself be the invite route).
    final page = Uri.base;
    if (page.scheme != 'http' && page.scheme != 'https') return '';
    return page.origin;
  }
  final base = Uri.base.resolve(href);
  if (base.scheme != 'http' && base.scheme != 'https') return '';
  final clean = Uri(
    scheme: base.scheme,
    userInfo: base.userInfo,
    host: base.host,
    port: base.hasPort ? base.port : null,
    path: base.path,
  );
  return clean.toString().replaceFirst(RegExp(r'/+$'), '');
}

/// replaceUrlPath rewrites the current history entry without adding one, so a
/// handled invite route leaves no token in the address bar (or a reload from
/// reopening the join dialog).
void replaceUrlPath(String path) {
  web.window.history.replaceState(null, '', path);
}
