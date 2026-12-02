// Screenshot-writing driver for Android/iOS/Web integration tests.
//
// `flutter test integration_test/...` on desktop does not need this file; it
// writes screenshots itself. On Android/iOS/Web the app-side
// `binding.takeScreenshot` calls are delivered here, and each PNG is written
// under build/screenshots.
import 'dart:io';

import 'package:integration_test/integration_test_driver_extended.dart';
import 'package:path/path.dart' as p;

Future<void> main() async {
  final dir = Directory(p.join('build', 'screenshots'));
  await integrationDriver(
    onScreenshot:
        (String name, List<int> bytes, [Map<String, Object?>? args]) async {
          await dir.create(recursive: true);
          await File(p.join(dir.path, '$name.png')).writeAsBytes(bytes);
          return true;
        },
  );
}
