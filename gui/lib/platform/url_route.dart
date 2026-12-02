/// url_route exposes the browser document base URL and history replacement on
/// Web, with no-op native fallbacks.
library;

export 'url_route_stub.dart' if (dart.library.js_interop) 'url_route_web.dart';
