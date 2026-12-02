import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/onboarding_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

// Real nsec vectors (engine-verified), since the form now rejects anything that
// is not a valid nsec or a bunker:// URI.
const _nsecA =
    'nsec1aked00cp8fd6c29qa2asff9lfyt3nt7p99rlzxzv75t2c3xdss8qtug6l3';
const _nsecB =
    'nsec10tmkyjkyeesx3qgy7k5p4ekr9ch2hzwvqv6pt4xwv4pl9gy0z8ds34pn56';

void main() {
  testWidgets('generate seeds the curated relay and broker defaults', (
    tester,
  ) async {
    final api = FakeConcordApi();
    var changed = 0;
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(api: api, onAccountChanged: () => changed++),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('onboarding-generate')));
    await tester.pumpAndSettle();

    expect(api.generateIdentityCalls, 1);
    expect(changed, 1);
    final saved = api.savedSettings;
    expect(saved, isNotNull);
    expect(saved!.relays, accountDefaultOutboxRelays);
    expect(saved.inboxRelays, accountDefaultInboxRelays);
    expect(saved.dmRelays, accountDefaultDmRelays);
    expect(saved.broker, accountDefaultBroker);

    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('generate seeds no defaults in offline mode (no relays)', (
    tester,
  ) async {
    final api = FakeConcordApi(relays: const <String>[]);
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(api: api, onAccountChanged: () {}),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('onboarding-generate')));
    await tester.pumpAndSettle();

    expect(api.generateIdentityCalls, 1);
    expect(api.savedSettings, isNull);

    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('importing the first secret seeds the curated defaults', (
    tester,
  ) async {
    final api = FakeConcordApi();
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(api: api, onAccountChanged: () {}),
      ),
    );
    await tester.pumpAndSettle();

    await tester.enterText(find.byType(TextField), _nsecA);
    await tester.pump();
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();

    expect(api.importedSecrets, <String>[_nsecA]);
    final saved = api.savedSettings;
    expect(saved, isNotNull);
    expect(saved!.relays, accountDefaultOutboxRelays);
    expect(saved.inboxRelays, accountDefaultInboxRelays);
    expect(saved.dmRelays, accountDefaultDmRelays);
    expect(saved.broker, accountDefaultBroker);

    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('a second account does not reseed the curated defaults', (
    tester,
  ) async {
    final api = FakeConcordApi();
    api.accounts = <String>['existing-account'];
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(api: api, onAccountChanged: () {}),
      ),
    );
    await tester.pumpAndSettle();

    await tester.enterText(find.byType(TextField), _nsecB);
    await tester.pump();
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();

    expect(api.importedSecrets, <String>[_nsecB]);
    expect(api.savedSettings, isNull);

    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('secret field enables and submits a bunker URI on Enter', (
    tester,
  ) async {
    final api = FakeConcordApi();
    var changed = 0;
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(api: api, onAccountChanged: () => changed++),
      ),
    );
    await tester.pumpAndSettle();

    // The import button is disabled until the field has content.
    expect(
      tester
          .widget<OutlinedButton>(find.widgetWithText(OutlinedButton, 'Log in'))
          .onPressed,
      isNull,
    );

    await tester.enterText(
      find.byType(TextField),
      'bunker://abc?relay=wss://relay.example',
    );
    await tester.pump();
    expect(
      tester
          .widget<OutlinedButton>(find.widgetWithText(OutlinedButton, 'Log in'))
          .onPressed,
      isNotNull,
    );

    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();

    expect(api.loggedInBunkers, <String>[
      'bunker://abc?relay=wss://relay.example',
    ]);
    expect(changed, 1);

    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('rejects input that is neither an nsec nor a bunker URI', (
    tester,
  ) async {
    final api = FakeConcordApi();
    var changed = 0;
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(api: api, onAccountChanged: () => changed++),
      ),
    );
    await tester.pumpAndSettle();

    // A short hex string used to be zero-padded into a valid key and log the
    // user in; now it must be rejected before any engine call.
    await tester.enterText(find.byType(TextField), 'cafe');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();

    expect(api.importedSecrets, isEmpty);
    expect(api.loggedInBunkers, isEmpty);
    expect(changed, 0);
    expect(find.text('Enter an nsec or a bunker:// URI.'), findsOneWidget);

    await api.events.close();
    await api.presenceEvents.close();
  });
}
