import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/features/app_theme.dart';
import 'package:concord/features/loading_status.dart';

void main() {
  Widget wrap(Widget child) => MaterialApp(
    theme: AppTheme.light,
    home: Scaffold(body: child),
  );

  testWidgets('names the step next to an indeterminate bar', (tester) async {
    await tester.pumpWidget(
      wrap(
        const LoadingStatus(
          label: 'Opening #general…',
          detail: 'Fetching the newest messages',
        ),
      ),
    );
    await tester.pump(const Duration(milliseconds: 100));

    expect(find.text('Opening #general…'), findsOneWidget);
    expect(find.text('Fetching the newest messages'), findsOneWidget);
    final bar = tester.widget<LinearProgressIndicator>(
      find.byType(LinearProgressIndicator),
    );
    // Indeterminate: a bar that never claims progress it does not know.
    expect(bar.value, isNull);
    expect(find.byType(CircularProgressIndicator), findsNothing);
  });

  testWidgets('stays readable while it wraps in a narrow slot', (tester) async {
    await tester.pumpWidget(
      wrap(
        const SizedBox(
          width: 160,
          child: LoadingStatus(label: 'Loading your communities…'),
        ),
      ),
    );
    await tester.pump(const Duration(milliseconds: 100));

    final text = tester.widget<Text>(find.text('Loading your communities…'));
    expect(text.textAlign, TextAlign.center);
    expect(
      tester.getSize(find.byType(LinearProgressIndicator)).width,
      lessThanOrEqualTo(160),
    );
  });

  testWidgets('compact uses a small spinner and no bar', (tester) async {
    await tester.pumpWidget(
      wrap(const LoadingStatus(label: 'Loading older messages', compact: true)),
    );
    await tester.pump(const Duration(milliseconds: 100));

    expect(find.byType(LinearProgressIndicator), findsNothing);
    expect(find.byType(CircularProgressIndicator), findsOneWidget);
    expect(find.text('Loading older messages'), findsOneWidget);
  });
}
