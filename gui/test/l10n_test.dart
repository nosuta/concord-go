import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'package:concord/features/onboarding_screen.dart';
import 'package:concord/features/settings_screen.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/l10n/delegates.dart';

import 'fake_concord_api.dart';

void main() {
  testWidgets('renders English by default and Japanese when selected', (
    tester,
  ) async {
    final api = FakeConcordApi();

    Widget app(Locale locale, Widget home) => MaterialApp(
      locale: locale,
      localizationsDelegates: appLocalizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: home,
    );

    await tester.pumpWidget(
      app(
        const Locale('en'),
        OnboardingScreen(api: api, onAccountChanged: () {}),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Generate new identity'), findsOneWidget);

    await tester.pumpWidget(
      app(
        const Locale('ja'),
        OnboardingScreen(api: api, onAccountChanged: () {}),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('新しいIDを生成'), findsOneWidget);
  });

  testWidgets('settings screen exposes the language selector', (tester) async {
    await tester.binding.setSurfaceSize(const Size(800, 1600));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final api = FakeConcordApi();

    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('en'),
        localizationsDelegates: appLocalizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: SettingsScreen(
          api: api,
          onThemeChanged: (_) {},
          onLocaleChanged: (_) {},
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Language'), findsOneWidget);
    expect(find.text('English'), findsOneWidget);
    expect(find.text('日本語'), findsOneWidget);
  });
}
