// Live smoke: log in with a real account and confirm the engine loads the
// account's real communities over real relays.
//
// The account secret is read from `--dart-define=CONCORD_SECRET=...` (or
// `--dart-define-from-file=../.env`), so it never appears in the command line or
// logs. Without it the test is skipped. `BLOSSOM_SERVER` (same `.env`) enables
// the live Blossom upload round-trip step.
//
// Run (headless Web):
//   chromedriver --port=4444 &
//   flutter drive \
//     --driver=test_driver/integration_test.dart \
//     --target=integration_test/live_smoke_test.dart \
//     -d web-server --browser-name=chrome --web-port=8080 \
//     --web-header=Cross-Origin-Opener-Policy=same-origin \
//     --web-header=Cross-Origin-Embedder-Policy=require-corp \
//     --dart-define-from-file=../.env
import 'dart:convert';
import 'dart:typed_data';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/nostr_key.dart';

import 'support/harness.dart';

/// The account secret (64-char hex), from `--dart-define=CONCORD_SECRET=...`.
const String _secret = String.fromEnvironment('CONCORD_SECRET');

/// The live Blossom server, from `--dart-define=BLOSSOM_SERVER=...` (`.env`).
/// Empty skips the upload round-trip.
const String _blossomServer = String.fromEnvironment('BLOSSOM_SERVER');

/// A 1x1 transparent PNG, enough to prove an upload/fetch round-trip.
final Uint8List _pngBytes = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
);

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  testWidgets('live smoke: a real account loads real communities', (
    tester,
  ) async {
    if (_secret.isEmpty) {
      markTestSkipped('CONCORD_SECRET not provided');
      return;
    }
    forceEnglish(tester);
    // Default (curated) relays: the same set onboarding seeds and the engine
    // bootstraps from, so the account's Community List is reachable.
    final api = ConcordApi();
    await bootApp(tester, api: api);

    // Import the real account on the onboarding screen.
    await pumpUntil(
      tester,
      find.byKey(const Key('onboarding-secret')),
      timeout: const Duration(seconds: 120),
      reason: 'onboarding',
    );
    // The login form only accepts an nsec or a bunker:// URI, so wrap the raw
    // hex secret from the environment as an nsec before entering it.
    await tester.enterText(
      find.byKey(const Key('onboarding-secret')),
      encodeNsec(_secret),
    );
    await tester.pump();
    await tapWhenReady(tester, find.byKey(const Key('onboarding-login')));

    // The workspace (rail) proves the import succeeded.
    await pumpUntil(
      tester,
      find.byKey(const Key('rail-add-community')),
      timeout: const Duration(seconds: 120),
      reason: 'logged-in workspace',
    );
    // GUI-166: the rail holds its startup spinner until the Community List
    // fetch is confirmed, so a fresh store never tells this account it has no
    // communities while the memberships are still arriving.
    expect(find.text('No communities yet'), findsNothing);
    await screenshot(tester, 'live-01-workspace');

    // Live Blossom round trip (when BLOSSOM_SERVER is set): upload an encrypted
    // blob, then fetch and decrypt it back.
    if (_blossomServer.isNotEmpty) {
      final ref = await api.uploadMedia(
        server: _blossomServer,
        contentType: 'image/png',
        data: _pngBytes,
        encrypt: true,
      );
      expect(ref.url, isNotEmpty, reason: 'Blossom upload returned no url');
      final roundTrip = await api.getMedia(ref);
      expect(roundTrip, isNotNull, reason: 'Blossom fetch returned nothing');
      expect(
        roundTrip,
        equals(_pngBytes),
        reason: 'Blossom round trip mismatch',
      );
      await screenshot(tester, 'live-03-blossom');
    }

    // Poll the engine directly: the rail paints from listCommunities(). Real
    // relays + the Community List sync can take a while on a cold store.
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
    await screenshot(tester, 'live-02-community');
  });
}
