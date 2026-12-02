import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/features/worker_crashed_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

Widget _host(Widget child) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: child,
);

void main() {
  testWidgets('shows the reload prompt and the reported reason', (
    tester,
  ) async {
    var reloads = 0;
    await tester.pumpWidget(
      _host(
        WorkerCrashedScreen(
          reason: 'go-exited: Go main stopped',
          onReload: () => reloads++,
        ),
      ),
    );

    expect(find.text('The app stopped responding'), findsOneWidget);
    expect(find.textContaining('go-exited'), findsOneWidget);

    await tester.tap(find.byKey(const Key('worker-crashed-reload')));
    expect(reloads, 1);
  });

  testWidgets('always offers reload, even without a reason', (tester) async {
    await tester.pumpWidget(_host(const WorkerCrashedScreen()));
    expect(find.text('The app stopped responding'), findsOneWidget);
    expect(find.byKey(const Key('worker-crashed-reload')), findsOneWidget);
  });
}
