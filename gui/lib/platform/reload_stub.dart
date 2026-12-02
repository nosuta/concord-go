/// Non-web fallback for page reload. Native builds cannot reload the app from
/// Dart, so the button is hidden.
library;

bool reloadSupported() => false;

void reloadPage() {}
