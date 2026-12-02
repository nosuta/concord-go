import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/app_shell.dart';
import 'package:concord/features/onboarding_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

FakeConcordApi _api() => FakeConcordApi()
  ..activeAccount = 'me'
  ..communities = <Community>[
    const Community(
      id: 'com',
      account: 'me',
      name: 'Test',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
    ),
  ]
  ..channelsByCommunity['com'] = <Channel>[
    const Channel(id: 'chan', name: 'general', private: false, epoch: 0),
  ];

Widget _shell(FakeConcordApi api, String pubkey, VoidCallback onChanged) =>
    MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: AppShell(
        api: api,
        onAccountChanged: onChanged,
        onThemeChanged: (_) {},
        onLocaleChanged: (_) {},
        isNip07Available: () => true,
        getNip07PublicKey: () async => pubkey,
      ),
    );

void main() {
  setUp(ConcordData.clear);

  test('isActiveAccount normalizes hex case and whitespace', () {
    final api = ConcordApi()..activeAccount = 'ABcd';
    expect(api.isActiveAccount(' abcd '), isTrue);
    expect(api.isActiveAccount('other'), isFalse);
  });

  testWidgets('same-account NIP-07 login is cancelled with a message', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    var changes = 0;
    await tester.pumpWidget(_shell(api, 'me', () => changes++));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.byKey(const Key('account-login-nip07')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('account-login-nip07')));
    await tester.pumpAndSettle();

    expect(
      find.text('You are already logged in with this account.'),
      findsOneWidget,
    );
    expect(api.loggedInNip07, isEmpty);
    expect(changes, 0);
    // The rail is untouched: no cache clear without a reload.
    expect(find.byKey(const Key('rail-com')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('another account can still log in with NIP-07', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    var changes = 0;
    await tester.pumpWidget(_shell(api, 'other', () => changes++));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.byKey(const Key('account-login-nip07')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('account-login-nip07')));
    await tester.pumpAndSettle();

    expect(api.loggedInNip07, <String>['other']);
    expect(changes, 1);
    expect(
      find.text('You are already logged in with this account.'),
      findsNothing,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('onboarding rejects the active account inline', (tester) async {
    final api = _api();
    var changes = 0;
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: OnboardingScreen(
          api: api,
          isNip07Available: () => true,
          getNip07PublicKey: () async => 'me',
          onAccountChanged: () => changes++,
        ),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.text('Log in with NIP-07'));
    await tester.pumpAndSettle();

    expect(
      find.text('You are already logged in with this account.'),
      findsOneWidget,
    );
    expect(api.loggedInNip07, isEmpty);
    expect(changes, 0);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });
}
