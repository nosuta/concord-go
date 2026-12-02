// Reloads the host app after the web worker has died. A TinyGo -panic=trap
// release worker cannot be restarted in place, so a full page reload is the
// only reliable recovery; on native there is nothing to reload.

export 'app_reload_stub.dart'
    if (dart.library.js_interop) 'app_reload_web.dart';
