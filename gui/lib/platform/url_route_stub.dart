/// Native implementation of the URL-route helpers. Exposing nothing keeps
/// `package:web` out of native builds and makes the calls no-ops.
library;

/// appBaseUrl returns the browser document's base URL (honouring a Subpath
/// deployment's `<base href>`), or an empty string off the Web.
String appBaseUrl() => '';

/// replaceUrlPath replaces the current browser history entry. It is a no-op on
/// native, where there is no document URL to rewrite.
void replaceUrlPath(String path) {}
