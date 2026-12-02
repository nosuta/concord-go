import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';

export 'fake_nip07_web.dart' show installFakeNip07;

/// resetAppState is a no-op on web: `flutter drive -d web-server` has
/// ChromeDriver launch Chrome with a fresh temporary profile, so OPFS starts
/// empty on every run.
Future<void> resetAppState() async {}

/// captureScreenshot on web uses the official driver path: the test asks the
/// host (via `flutter drive` + `test_driver/integration_test.dart`) to grab
/// the browser page and write the PNG.
Future<void> captureScreenshot(
  WidgetTester tester,
  String name,
  Key boundaryKey,
) async {
  await IntegrationTestWidgetsFlutterBinding.instance.takeScreenshot(name);
}
