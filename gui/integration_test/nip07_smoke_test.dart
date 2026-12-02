// NIP-07 smoke: log in through a fake `window.nostr` backed by CONCORD_SECRET,
// with no browser extension, and confirm the engine treats the account as
// external and loads the account's real communities over real relays. This
// exercises the NIP-07 code path (Go->Dart reverse calls, per-wrap NIP-44) that
// the extensionless environment otherwise cannot reach.
//
// The account secret is read from `--dart-define=CONCORD_SECRET=...` (or
// `--dart-define-from-file=../.env`), so it never appears in the command line or
// logs. Without it the test is skipped.
//
// Run (headless Web, same flags as the offline/live smoke):
//   chromedriver --port=4444 &
//   flutter drive \
//     --driver=test_driver/integration_test.dart \
//     --target=integration_test/nip07_smoke_test.dart \
//     -d web-server --browser-name=chrome --web-port=8080 \
//     --dart-define-from-file=../.env
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/nip07/nip07.dart';

import 'support/harness.dart';

/// The account secret (64-char hex), from `--dart-define=CONCORD_SECRET=...`.
const String _secret = String.fromEnvironment('CONCORD_SECRET');

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  testWidgets('nip07 smoke: a fake extension logs in and loads communities', (
    tester,
  ) async {
    if (_secret.isEmpty) {
      markTestSkipped('CONCORD_SECRET not provided');
      return;
    }
    forceEnglish(tester);
    // Install the fake window.nostr before the app builds so onboarding shows
    // the NIP-07 login button.
    await installFakeNip07(_secret);
    expect(
      nip07Available(),
      isTrue,
      reason: 'the fake window.nostr must be installed',
    );

    final api = ConcordApi();
    await bootApp(tester, api: api);

    await pumpUntil(
      tester,
      find.byIcon(Icons.extension),
      timeout: const Duration(seconds: 120),
      reason: 'nip07 login button',
    );
    await tapWhenReady(tester, find.byIcon(Icons.extension));

    // The workspace (rail) proves the external account logged in.
    await pumpUntil(
      tester,
      find.byKey(const Key('rail-add-community')),
      timeout: const Duration(seconds: 120),
      reason: 'logged-in workspace',
    );
    await screenshot(tester, 'nip07-01-workspace');

    // Poll the engine: the rail paints from listCommunities(), which the
    // external account reads through NIP-44 via the fake extension.
    var communities = const <Community>[];
    final deadline = DateTime.now().add(const Duration(seconds: 240));
    while (DateTime.now().isBefore(deadline)) {
      communities = (await api.listCommunities()).communities;
      if (communities.isNotEmpty) break;
      await tester.pump(const Duration(seconds: 2));
    }
    if (communities.isEmpty) {
      fail('no communities after 240s; relays=${api.settings.relays}');
    }
    await tester.pump(const Duration(seconds: 2));
    await screenshot(tester, 'nip07-02-community');
  });
}
