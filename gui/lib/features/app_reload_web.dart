// Web reload entry point for the worker-death recovery screen.

import 'package:web/web.dart' as web;

/// Reloads the page. Used to recover from an unrecoverable worker death.
void reloadApp() {
  web.window.location.reload();
}
