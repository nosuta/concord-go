import 'dart:io';
import 'dart:ui' as ui;

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';

/// resetAppState deletes the app's persisted store so a run always starts at
/// onboarding. The app encryption key stays in the OS keychain; only accounts,
/// communities, and settings are dropped. Best-effort: if the directory cannot
/// be resolved or removed, the caller must tolerate landing on Home instead.
Future<void> resetAppState() async {
  try {
    final dir = await getApplicationSupportDirectory();
    if (await dir.exists()) {
      await dir.delete(recursive: true);
    }
  } catch (error) {
    // ignore: avoid_print
    print('resetAppState: skipped ($error)');
  }
}

/// installFakeNip07 is a no-op off the web: native targets have no window.nostr
/// and the fake signer is a web-only test affordance.
Future<void> installFakeNip07(String secret) async {}

/// captureScreenshot records the current UI.
///
/// On Android and iOS the official `binding.takeScreenshot` path is used and a
/// `test_driver/integration_test.dart` run (`flutter drive`) writes the PNGs.
/// On desktop the integration_test plugin does not implement
/// `captureScreenshot`, so the app-side RepaintBoundary is rendered to a PNG
/// and written directly.
///
/// The output directory is `SCREENSHOT_DIR` when set and writable, else
/// `concord-screenshots` under the process temp directory. macOS apps are
/// sandboxed, so a repo-relative `SCREENSHOT_DIR` is denied and the temp
/// directory (outside the container, host-readable) is used instead; the
/// written path is printed.
Future<void> captureScreenshot(
  WidgetTester tester,
  String name,
  Key boundaryKey,
) async {
  final binding = IntegrationTestWidgetsFlutterBinding.instance;
  if (Platform.isAndroid || Platform.isIOS) {
    await binding.takeScreenshot(name);
    return;
  }
  final boundary = tester.renderObject<RenderRepaintBoundary>(
    find.byKey(boundaryKey),
  );
  final image = await boundary.toImage(pixelRatio: 2.0);
  final data = await image.toByteData(format: ui.ImageByteFormat.png);
  image.dispose();
  if (data == null) return;
  final dir = await _screenshotDir();
  final file = File(p.join(dir.path, '$name.png'));
  await file.writeAsBytes(data.buffer.asUint8List());
  // ignore: avoid_print
  print('screenshot -> ${file.path}');
}

Directory? _resolvedScreenshotDir;

Future<Directory> _screenshotDir() async {
  final cached = _resolvedScreenshotDir;
  if (cached != null) return cached;
  const configured = String.fromEnvironment('SCREENSHOT_DIR');
  if (configured.isNotEmpty) {
    final dir = Directory(configured);
    try {
      await dir.create(recursive: true);
      return _resolvedScreenshotDir = dir;
    } on FileSystemException catch (error) {
      // Sandboxed macOS denies writes outside the container; fall through to
      // the temp directory and report why.
      // ignore: avoid_print
      print('screenshot dir $configured is not writable ($error)');
    }
  }
  final fallback = Directory(
    p.join(Directory.systemTemp.path, 'concord-screenshots'),
  );
  await fallback.create(recursive: true);
  return _resolvedScreenshotDir = fallback;
}
