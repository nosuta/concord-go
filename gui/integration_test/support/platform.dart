/// Platform-specific integration-test helpers.
///
/// The web build has no `dart:io`, so screenshot capture and app-state reset
/// are split behind a conditional export.
library;

export 'platform_io.dart' if (dart.library.js_interop) 'platform_web.dart';
