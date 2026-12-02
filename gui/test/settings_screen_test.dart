import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/feature_flags.dart';
import 'package:concord/features/settings_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

Widget _host(FakeConcordApi api) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Builder(
    builder: (context) => Scaffold(
      body: Center(
        child: ElevatedButton(
          onPressed: () => Navigator.of(context).push(
            MaterialPageRoute<void>(
              builder: (_) => SettingsScreen(
                api: api,
                onThemeChanged: (_) {},
                onLocaleChanged: (_) {},
              ),
            ),
          ),
          child: const Text('open'),
        ),
      ),
    ),
  ),
);

void main() {
  tearDown(() => inboxFeatureEnabled = false);

  testWidgets('reveals the nsec only after the warning', (tester) async {
    await tester.binding.setSurfaceSize(const Size(800, 1600));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(_host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    await tester.scrollUntilVisible(
      find.byKey(const Key('settings-backup-key')),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.byKey(const Key('settings-backup-key')));
    await tester.pumpAndSettle();
    expect(find.text('Reveal secret key?'), findsOneWidget);
    // Nothing is exported until the user confirms the warning.
    expect(find.byKey(const Key('settings-nsec')), findsNothing);

    await tester.tap(find.byKey(const Key('settings-backup-reveal')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('settings-nsec')), findsOneWidget);
  });

  testWidgets('deletes the active account after confirmation', (tester) async {
    await tester.binding.setSurfaceSize(const Size(800, 1800));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..accounts = <String>['me'];

    await tester.pumpWidget(_host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    await tester.scrollUntilVisible(
      find.byKey(const Key('settings-delete-account')),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.byKey(const Key('settings-delete-account')));
    await tester.pumpAndSettle();
    expect(find.text('Delete this account?'), findsOneWidget);

    await tester.tap(find.byKey(const Key('settings-delete-confirm')));
    await tester.pumpAndSettle();

    expect(api.deletedAccounts, contains('me'));
    expect(find.byType(SettingsScreen), findsNothing);
  });

  testWidgets('saves outbox and inbox relays, preserving DM relays', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(800, 1600));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..settings = const AppSettings(
        relays: <String>['wss://out.example'],
        inboxRelays: <String>['wss://in.example'],
        dmRelays: <String>['wss://dm.example'],
        theme: 'system',
      );

    await tester.pumpWidget(_host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    // The DM relay field is hidden with the Inbox/DM feature; outbox and inbox
    // are still prefilled from the persisted settings.
    expect(
      tester
          .widget<TextField>(find.byKey(const Key('settings-outbox')))
          .controller!
          .text,
      'wss://out.example',
    );
    expect(
      tester
          .widget<TextField>(find.byKey(const Key('settings-inbox')))
          .controller!
          .text,
      'wss://in.example',
    );
    expect(find.byKey(const Key('settings-dm')), findsNothing);

    await tester.enterText(
      find.byKey(const Key('settings-outbox')),
      'wss://a.example\nwss://b.example',
    );
    await tester.enterText(
      find.byKey(const Key('settings-inbox')),
      'wss://c.example',
    );
    await tester.tap(find.widgetWithText(FilledButton, 'Save'));
    await tester.pumpAndSettle();

    expect(api.savedSettings!.relays, <String>[
      'wss://a.example',
      'wss://b.example',
    ]);
    expect(api.savedSettings!.inboxRelays, <String>['wss://c.example']);
    // Hidden, not erased: restoring the feature must not lose the user's relays.
    expect(api.savedSettings!.dmRelays, <String>['wss://dm.example']);
  });

  testWidgets('saves the invite link base URL', (tester) async {
    await tester.binding.setSurfaceSize(const Size(800, 1600));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..settings = const AppSettings(
        relays: <String>[],
        theme: 'system',
        inviteLinkBase: 'https://old.example',
      );

    await tester.pumpWidget(_host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    final field = find.byKey(const Key('settings-invite-base'));
    await tester.scrollUntilVisible(
      field,
      200,
      scrollable: find.byType(Scrollable).first,
    );
    expect(
      tester.widget<TextField>(field).controller!.text,
      'https://old.example',
    );

    await tester.enterText(field, 'https://new.example/');
    final save = find.widgetWithText(FilledButton, 'Save');
    await tester.scrollUntilVisible(
      save,
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(save);
    await tester.pumpAndSettle();

    expect(api.savedSettings!.inviteLinkBase, 'https://new.example/');
  });

  testWidgets('DM relay field returns when the Inbox feature is enabled', (
    tester,
  ) async {
    inboxFeatureEnabled = true;
    await tester.binding.setSurfaceSize(const Size(800, 1600));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..settings = const AppSettings(
        relays: <String>[],
        dmRelays: <String>['wss://dm.example'],
        theme: 'system',
      );

    await tester.pumpWidget(_host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('settings-dm')), findsOneWidget);
    expect(
      tester
          .widget<TextField>(find.byKey(const Key('settings-dm')))
          .controller!
          .text,
      'wss://dm.example',
    );
  });

  testWidgets('refreshes persisted settings on open', (tester) async {
    await tester.binding.setSurfaceSize(const Size(800, 1600));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    // The startup snapshot is empty; the engine's persisted settings (adopted
    // from the account's advertised relay lists after login) differ, so opening
    // the screen must re-read them.
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..settings = const AppSettings(relays: <String>[], theme: 'system')
      ..getSettingsResult = const AppSettings(
        relays: <String>['wss://synced-out.example'],
        inboxRelays: <String>['wss://synced-in.example'],
        dmRelays: <String>['wss://synced-dm.example'],
        theme: 'system',
      );

    await tester.pumpWidget(_host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(api.getSettingsCalls, 1);
    expect(
      tester
          .widget<TextField>(find.byKey(const Key('settings-outbox')))
          .controller!
          .text,
      'wss://synced-out.example',
    );
    expect(
      tester
          .widget<TextField>(find.byKey(const Key('settings-inbox')))
          .controller!
          .text,
      'wss://synced-in.example',
    );
    expect(find.byKey(const Key('settings-dm')), findsNothing);
  });
}
