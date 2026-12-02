/// reloadPage reloads the current page on Web (used by the Inbox system row to
/// pick up a new deployment after "Reload"); on native it is a no-op and
/// [reloadSupported] is false so the UI can hide the button.
library;

export 'reload_stub.dart' if (dart.library.js_interop) 'reload_web.dart';
