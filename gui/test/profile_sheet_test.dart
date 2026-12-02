import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/profile_sheet.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

// A valid 64-hex key so the sheet can render a full npub.
const String hex =
    '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';

const Profile alice = Profile(
  pubkey: hex,
  name: 'alice',
  displayName: 'Alice',
  about: 'Hello there',
  picture: '',
  nip05: 'alice@example.com',
);

Widget host(ConcordApi api, {String pubkey = hex, Profile? profile}) =>
    MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(
        body: Builder(
          builder: (context) => Center(
            child: ElevatedButton(
              onPressed: () => showProfileSheet(
                context,
                api: api,
                pubkey: pubkey,
                profile: profile,
              ),
              child: const Text('open'),
            ),
          ),
        ),
      ),
    );

void main() {
  testWidgets('renders kind-0 metadata from the passed profile', (
    tester,
  ) async {
    final api = FakeConcordApi();
    await tester.pumpWidget(host(api, profile: alice));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.text('Alice'), findsOneWidget);
    expect(find.text('Hello there'), findsOneWidget);
    expect(find.text('alice@example.com'), findsOneWidget);
    expect(find.text(encodeNpub(hex)), findsOneWidget);
  });

  testWidgets('resolves metadata from the engine when none is passed', (
    tester,
  ) async {
    final api = FakeConcordApi()..profilesByPubkey[hex] = alice;
    await tester.pumpWidget(host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(api.profileRequests, contains(hex));
    expect(find.text('Alice'), findsOneWidget);
    expect(find.text('Hello there'), findsOneWidget);
  });

  testWidgets('falls back to the shortened npub without metadata', (
    tester,
  ) async {
    final api = FakeConcordApi();
    await tester.pumpWidget(host(api));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.text(shortNpub(hex)), findsOneWidget);
  });

  testWidgets('copies the npub from the key block', (tester) async {
    final api = FakeConcordApi();
    final calls = <MethodCall>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        calls.add(call);
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      ),
    );

    await tester.pumpWidget(host(api, profile: alice));
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('profile-copy-npub')));
    await tester.pump();

    final copy = calls.firstWhere((call) => call.method == 'Clipboard.setData');
    expect((copy.arguments as Map<Object?, Object?>)['text'], encodeNpub(hex));
    expect(find.text('Copied'), findsOneWidget);
  });

  testWidgets('linkifies the bio: a shortened URL and an @npub mention', (
    tester,
  ) async {
    const bob =
        '0000000000000000000000000000000000000000000000000000000000000001';
    final api = FakeConcordApi()
      ..profilesByPubkey[bob] = const Profile(
        pubkey: bob,
        name: 'bob',
        displayName: 'Bob',
        about: '',
        picture: '',
        nip05: '',
      );
    await tester.pumpWidget(
      host(
        api,
        profile: const Profile(
          pubkey: hex,
          name: 'alice',
          displayName: 'Alice',
          about: 'see https://example.com/longer/path/here',
          picture: '',
          nip05: '',
        ),
      ),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    // The raw URL is replaced by its shortened form.
    expect(find.textContaining('example.com/longer'), findsOneWidget);
    expect(find.textContaining('https://example.com'), findsNothing);
  });

  testWidgets('resolves and opens a profile mentioned in the bio', (
    tester,
  ) async {
    const bob =
        '0000000000000000000000000000000000000000000000000000000000000001';
    final bobNpub = encodeNpub(bob);
    final api = FakeConcordApi()
      ..profilesByPubkey[bob] = const Profile(
        pubkey: bob,
        name: 'bob',
        displayName: 'Bob',
        about: '',
        picture: '',
        nip05: '',
      );
    await tester.pumpWidget(
      host(
        api,
        profile: Profile(
          pubkey: hex,
          name: 'alice',
          displayName: 'Alice',
          about: 'hi @$bobNpub',
          picture: '',
          nip05: '',
        ),
      ),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.textContaining('@Bob'), findsOneWidget);
    // Tapping the mention stacks that profile's own sheet.
    await tester.tap(find.textContaining('@Bob'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('profile-copy-npub')), findsNWidgets(2));
  });
}
