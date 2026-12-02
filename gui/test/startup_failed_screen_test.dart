import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/features/startup_failed_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

Widget _host(Widget child) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: child,
);

void main() {
  testWidgets('shows the engine error, the storage hint, and reload', (
    tester,
  ) async {
    var reloads = 0;
    await tester.pumpWidget(
      _host(
        StartupFailedScreen(
          error: 'the local database is in use by another window',
          onReload: () => reloads++,
        ),
      ),
    );

    expect(find.text('Could not start the app'), findsOneWidget);
    expect(find.textContaining('database is in use'), findsOneWidget);
    expect(find.textContaining('quit the browser completely'), findsOneWidget);

    await tester.tap(find.byKey(const Key('startup-reload')));
    expect(reloads, 1);
  });

  testWidgets('hides the reload button when no callback is given', (
    tester,
  ) async {
    await tester.pumpWidget(_host(const StartupFailedScreen()));
    expect(find.text('Could not start the app'), findsOneWidget);
    expect(find.byKey(const Key('startup-reload')), findsNothing);
  });
}
