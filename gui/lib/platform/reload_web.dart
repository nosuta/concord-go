/// Web implementation of page reload, used by the Inbox system row after a new
/// deployment is served.
library;

import 'package:web/web.dart' as web;

bool reloadSupported() => true;

void reloadPage() {
  web.window.location.reload();
}
