/// Shared harness for Concord's integration tests.
///
/// The tests boot the real app (native Go engine through the godash bridge) so
/// the whole stack is exercised. `bootApp` wraps the app in a RepaintBoundary
/// so the non-web screenshot fallback can render it without the integration_test
/// plugin.
library;

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/main.dart';

import 'platform.dart';

export 'platform.dart' show resetAppState, installFakeNip07;

/// Key on the RepaintBoundary wrapping the app; screenshots render this.
const Key screenshotBoundaryKey = ValueKey<String>(
  'concord-screenshot-boundary',
);

/// forceEnglish pins the platform locale to English so tests can assert on
/// stable strings regardless of the host locale. The persisted app locale
/// (settings) still wins if a run set one.
void forceEnglish(WidgetTester tester) {
  final dispatcher = tester.binding.platformDispatcher;
  dispatcher.localeTestValue = const Locale('en');
  dispatcher.localesTestValue = const <Locale>[Locale('en')];
  addTearDown(() {
    dispatcher.clearLocaleTestValue();
    dispatcher.clearLocalesTestValue();
  });
}

/// bootApp configures the bridge and mounts [ConcordApp]. Passing [api] lets a
/// test run the real engine with no relays, so the flow stays offline.
Future<void> bootApp(WidgetTester tester, {ConcordApi? api}) async {
  configureBridge();
  // IntegrationTestWidgetsFlutterBinding disables the mock text-input channel
  // (so the real IME works on device); re-enable it so `tester.enterText` can
  // drive TextFields.
  tester.testTextInput.register();
  addTearDown(tester.testTextInput.unregister);
  await tester.pumpWidget(
    RepaintBoundary(
      key: screenshotBoundaryKey,
      child: ConcordApp(api: api),
    ),
  );
}

/// pumpUntil pumps frames until [finder] matches or [timeout] elapses. It is
/// used instead of `pumpAndSettle` because the startup spinner never settles.
Future<void> pumpUntil(
  WidgetTester tester,
  Finder finder, {
  Duration timeout = const Duration(seconds: 30),
  String? reason,
}) async {
  final deadline = DateTime.now().add(timeout);
  while (DateTime.now().isBefore(deadline)) {
    await tester.pump(const Duration(milliseconds: 100));
    if (finder.evaluate().isNotEmpty) return;
  }
  throw TestFailure('timed out waiting for ${reason ?? finder.toString()}');
}

/// settle pumps a couple of frames so a route or dialog transition finishes
/// before the test interacts with (or screenshots) the new screen.
Future<void> settle(
  WidgetTester tester, [
  Duration duration = const Duration(milliseconds: 400),
]) async {
  await tester.pump(duration);
  await tester.pump(duration);
}

/// waitVisible pumps until [finder] is inside the app's bounds. Route and
/// dialog transitions slide widgets in, so a widget can exist while still
/// being off-screen; interacting then misses.
Future<void> waitVisible(
  WidgetTester tester,
  Finder finder, {
  Duration timeout = const Duration(seconds: 30),
}) async {
  final deadline = DateTime.now().add(timeout);
  while (DateTime.now().isBefore(deadline)) {
    await tester.pump(const Duration(milliseconds: 50));
    if (finder.evaluate().isEmpty) continue;
    final app = find.byType(MaterialApp);
    if (app.evaluate().isEmpty) continue;
    // getRect can throw while a route is mid-transition or a widget has no
    // render box yet; keep polling instead of failing the test.
    Rect view;
    Rect target;
    try {
      view = tester.getRect(app.first);
      target = tester.getRect(finder);
    } catch (_) {
      continue;
    }
    const slack = 0.5;
    if (target.left >= view.left - slack &&
        target.top >= view.top - slack &&
        target.right <= view.right + slack &&
        target.bottom <= view.bottom + slack) {
      return;
    }
  }
  throw TestFailure('timed out waiting for ${finder.toString()} to settle');
}

/// tapWhenReady waits until [finder] is visible, then taps it.
Future<void> tapWhenReady(WidgetTester tester, Finder finder) async {
  await waitVisible(tester, finder);
  await tester.tap(finder);
}

/// screenshot captures the current frame under [name].
Future<void> screenshot(WidgetTester tester, String name) =>
    captureScreenshot(tester, name, screenshotBoundaryKey);
