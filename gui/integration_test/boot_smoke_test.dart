// Minimal release boot smoke test.
//
// Unlike offline_smoke_test.dart this takes NO screenshots, so it is fast and
// runs under `flutter drive --release --wasm` (the production Web build mode).
// It boots the real engine through the godash bridge and asserts the app reaches
// onboarding instead of a blank screen, a worker-crash screen, or an exception.
//
// Run (headless Web, production compiler):
//   chromedriver --port=4444 &
//   flutter drive \
//     --driver=test_driver/integration_test.dart \
//     --target=integration_test/boot_smoke_test.dart \
//     --release --wasm \
//     -d web-server --browser-name=chrome --web-port=8080 \
//     --web-header=Cross-Origin-Opener-Policy=same-origin \
//     --web-header=Cross-Origin-Embedder-Policy=require-corp \
//     --dart-define=CONCORD_SAB_RING=true
//
// The `web/` worker assets must be the release build (TinyGo worker +
// TinyGo wasm_exec.js, i.e. `godash web build`). A standard-Go worker (~34 MB)
// boots slowly enough to trip the timeout.
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/worker_crashed_screen.dart';

import 'support/harness.dart';

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  testWidgets('release boot smoke: reaches onboarding, no worker crash', (
    tester,
  ) async {
    final previousOnError = FlutterError.onError;
    FlutterErrorDetails? firstError;
    FlutterError.onError = (details) {
      firstError ??= details;
      previousOnError?.call(details);
    };
    addTearDown(() => FlutterError.onError = previousOnError);

    forceEnglish(tester);
    // Real engine, no relays: everything stays local and deterministic.
    await bootApp(tester, api: ConcordApi(relays: const <String>[]));

    try {
      await pumpUntil(
        tester,
        find.byKey(const Key('onboarding-generate')),
        timeout: const Duration(seconds: 120),
        reason: 'onboarding (a worker crash or a hang shows its own screen)',
      );
    } catch (_) {
      if (firstError != null) {
        fail('FlutterError during boot: ${firstError!.exception}');
      }
      rethrow;
    }
    expect(find.byType(WorkerCrashedScreen), findsNothing);
  });
}
