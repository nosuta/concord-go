import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/call_panel.dart';
import 'package:concord/features/call_session.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/l10n/app_localizations_en.dart';
import 'package:concord/pb/event.pb.dart';

import 'fake_concord_api.dart';

const Community community = Community(
  id: 'com',
  account: 'me',
  name: 'Test',
  description: '',
  relays: <String>[],
  messageExpiration: 0,
  owner: 'me',
);

const Channel channel = Channel(
  id: 'chan',
  name: 'voice',
  private: false,
  epoch: 0,
);

CallSession _session(FakeConcordApi api, {Channel callChannel = channel}) =>
    CallSession(
      api: api,
      community: community,
      channel: callChannel,
      localizations: () => AppLocalizationsEn(),
    );

Widget _host(CallSession session) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(body: _CallHost(session: session)),
);

/// _CallHost mirrors the shell's focused-call layout: the panel sits above the
/// content inline and takes the whole body when maximized.
class _CallHost extends StatefulWidget {
  const _CallHost({required this.session});

  final CallSession session;

  @override
  State<_CallHost> createState() => _CallHostState();
}

class _CallHostState extends State<_CallHost> {
  bool _maximized = false;

  void _toggle() => setState(() => _maximized = !_maximized);

  @override
  Widget build(BuildContext context) {
    final panel = CallPanel(
      session: widget.session,
      maximized: _maximized,
      onToggleMaximize: _toggle,
    );
    return Column(
      children: [
        if (_maximized) Expanded(child: panel) else panel,
        if (!_maximized) const Expanded(child: SizedBox()),
      ],
    );
  }
}

FakeConcordApi _api() => FakeConcordApi()
  ..settings = const AppSettings(
    relays: <String>[],
    theme: 'system',
    broker: 'https://broker.example',
  );

void main() {
  testWidgets('starts the call and tracks live participants', (tester) async {
    final api = _api()
      ..participantsByChannel['chan'] = <CallParticipant>[
        const CallParticipant(
          author: 'aaaaaaaaaaaaaaaa',
          identity: 'sfu-1',
          broker: 'https://broker.example',
          at: 0,
          verified: true,
        ),
      ]
      ..profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
        pubkey: 'aaaaaaaaaaaaaaaa',
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      );

    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    // Starting announces presence and the panel renders the session.
    expect(find.byKey(const Key('call-panel')), findsOneWidget);
    expect(api.joinedCalls, contains('sfu-fake'));
    expect(session.participants.keys, contains('aaaaaaaaaaaaaaaa'));

    // A live presence join is added to the roster.
    api.presenceEvents.add(
      const Presence(
        author: 'bbbbbbbbbbbbbbbb',
        joined: true,
        identity: 'sfu-2',
        broker: 'https://broker.example',
        verified: false,
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(session.participants.keys, contains('bbbbbbbbbbbbbbbb'));

    // A leave removes a participant.
    api.presenceEvents.add(
      const Presence(
        author: 'aaaaaaaaaaaaaaaa',
        joined: false,
        identity: '',
        broker: '',
        verified: false,
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(session.participants.keys, isNot(contains('aaaaaaaaaaaaaaaa')));

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('tapping the call view maximizes and restores it', (
    tester,
  ) async {
    final api = _api();
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('call-panel')), findsOneWidget);

    await tester.tap(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel-maximized')), findsOneWidget);
    expect(find.byKey(const Key('call-panel')), findsNothing);

    await tester.tap(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel')), findsOneWidget);
    expect(find.byKey(const Key('call-panel-maximized')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('upgrades a missing participant name once it resolves', (
    tester,
  ) async {
    final api = _api()
      ..canModerateResult = true
      ..participantsByChannel['chan'] = <CallParticipant>[
        const CallParticipant(
          author: 'aaaaaaaaaaaaaaaa',
          identity: 'sfu-1',
          broker: 'https://broker.example',
          at: 0,
          verified: true,
        ),
      ];
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    // The moderation sheet names the roster, so the fallback is visible there.
    await tester.longPress(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();

    // No kind-0 for the member yet: the roster falls back to the key.
    expect(find.text(shortNpub('aaaaaaaaaaaaaaaa')), findsOneWidget);

    // The chat resolves the same author's kind-0 moments later. The call's
    // bounded retry must pick it up instead of pinning the npub for the call.
    api.profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
      pubkey: 'aaaaaaaaaaaaaaaa',
      name: 'alice',
      displayName: 'Alice',
      about: '',
      picture: '',
      nip05: '',
    );
    await tester.pump(const Duration(seconds: 10));
    await tester.pumpAndSettle();

    expect(find.text('Alice'), findsOneWidget);
    expect(find.text(shortNpub('aaaaaaaaaaaaaaaa')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('resolves the local account profile when the call starts', (
    tester,
  ) async {
    final api = _api()
      ..activeAccount = 'me'
      ..profilesByPubkey['me'] = const Profile(
        pubkey: 'me',
        name: 'me',
        displayName: 'Mine',
        about: '',
        picture: 'https://example.com/me.png',
        nip05: '',
      );
    final session = _session(api);
    await session.start();
    await tester.pumpAndSettle();

    // The roster is empty (our own presence is announced after the snapshot),
    // so the local tile would otherwise keep the key-shape placeholder.
    expect(session.profiles['me']?.picture, 'https://example.com/me.png');

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('refreshes the roster when the SFU reports an unknown peer', (
    tester,
  ) async {
    final api = _api();
    api.profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
      pubkey: 'aaaaaaaaaaaaaaaa',
      name: 'alice',
      displayName: 'Alice',
      about: '',
      picture: '',
      nip05: '',
    );
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();
    // The initial snapshot was empty, so the peer is not named yet.
    expect(find.text('Alice'), findsNothing);

    // The engine's presence fold lands while the media session already knows
    // the peer: the SFU hook re-reads the roster and the name appears.
    api.participantsByChannel['chan'] = <CallParticipant>[
      const CallParticipant(
        author: 'aaaaaaaaaaaaaaaa',
        identity: 'sfu-1',
        broker: 'https://broker.example',
        at: 0,
        verified: true,
      ),
    ];
    session.onSfuParticipant('sfu-1');
    await tester.pump(const Duration(milliseconds: 600));
    await tester.pumpAndSettle();

    expect(session.participants['aaaaaaaaaaaaaaaa']?.identity, 'sfu-1');
    expect(session.profiles['aaaaaaaaaaaaaaaa']?.displayName, 'Alice');

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('asks for a broker when none is configured', (tester) async {
    final api = FakeConcordApi()
      ..settings = const AppSettings(relays: <String>[], theme: 'system');

    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('call-panel')), findsOneWidget);
    expect(
      find.text('Set a broker origin in Settings to start a call.'),
      findsOneWidget,
    );
    expect(api.joinedCalls, isEmpty);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('leaving the call disconnects and announces the departure', (
    tester,
  ) async {
    final api = _api();
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    await session.leave();

    expect(api.leftCalls, contains('chan'));

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('hides media controls without SPEAK and VIDEO', (tester) async {
    // Connection is allowed; speaking and video are not.
    const listenOnly = Channel(
      id: 'chan',
      name: 'voice',
      private: false,
      epoch: 0,
      permissions: PermBits.viewChannel | PermBits.connect,
    );
    final api = _api();
    final session = _session(api, callChannel: listenOnly);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('call-listen-only')), findsOneWidget);
    expect(find.byKey(const Key('call-mic')), findsNothing);
    expect(find.byKey(const Key('call-camera')), findsNothing);
    expect(find.byKey(const Key('call-screenshare')), findsNothing);
    expect(find.byKey(const Key('call-switch-camera')), findsNothing);

    // The session refuses to publish media even if a control slips through.
    await session.setMicrophoneEnabled(true);
    await session.setCameraEnabled(true);
    await session.setScreenShareEnabled(true);
    expect(session.microphoneEnabled, isFalse);
    expect(session.cameraEnabled, isFalse);
    expect(session.screenShareEnabled, isFalse);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('mobile hides screen share and offers a camera switch', (
    tester,
  ) async {
    final api = _api();
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    // Screen sharing is unsupported on mobile; the front/back switch replaces it.
    expect(find.byKey(const Key('call-screenshare')), findsNothing);
    expect(find.byKey(const Key('call-switch-camera')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('pointer platforms show screen share, not the camera switch', (
    tester,
  ) async {
    final api = _api();
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('call-screenshare')), findsOneWidget);
    expect(find.byKey(const Key('call-switch-camera')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('renders other-transport members as informational only', (
    tester,
  ) async {
    final api = _api()
      ..canModerateResult = true
      ..participantsByChannel['chan'] = <CallParticipant>[
        const CallParticipant(
          author: 'cccccccccccccccc',
          identity: '',
          broker: '',
          at: 0,
          verified: true,
          transport: 'iroh',
          endpoint: 'abcdef',
          relay: 'https://relay.example',
          otherTransport: true,
        ),
      ];

    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    // The roster list under the call is gone, so the sheet carries the transport
    // note when moderation is available.
    expect(session.participants['cccccccccccccccc']?.otherTransport, isTrue);
    await tester.longPress(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(
      find.text('In another call (iroh) — you cannot join from here'),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('propagates other-transport presence through the stream', (
    tester,
  ) async {
    final api = _api()..canModerateResult = true;
    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    api.presenceEvents.add(
      const Presence(
        author: 'dddddddddddddddd',
        joined: true,
        identity: '',
        broker: '',
        verified: true,
        transport: 'iroh',
        endpoint: 'abcdef',
        relay: 'https://relay.example',
        otherTransport: true,
      ),
    );
    await tester.pump();
    await tester.pump();

    expect(session.participants['dddddddddddddddd']?.otherTransport, isTrue);
    await tester.longPress(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(
      find.text('In another call (iroh) — you cannot join from here'),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('long-pressing the call opens the moderation sheet on touch', (
    tester,
  ) async {
    final api = _api()
      ..activeAccount = 'me'
      ..canModerateResult = true
      ..participantsByChannel['chan'] = <CallParticipant>[
        const CallParticipant(
          author: 'eeeeeeeeeeeeeeee',
          identity: 'sfu-e',
          broker: 'https://broker.example',
          at: 0,
          verified: true,
        ),
      ];

    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    // Touch platforms get no floating icon; the long press is the affordance.
    expect(find.byKey(const Key('call-moderate')), findsNothing);
    await tester.longPress(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('call-mod-mute-eeeeeeeeeeeeeeee')));
    await tester.pumpAndSettle();

    expect(api.sentDirectives, <(String, String, String)>[
      ('eeeeeeeeeeeeeeee', 'mute', ''),
    ]);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  testWidgets('desktop moderation icon opens the sheet and skips the account', (
    tester,
  ) async {
    final api = _api()
      ..activeAccount = 'me'
      ..canModerateResult = true
      ..participantsByChannel['chan'] = <CallParticipant>[
        const CallParticipant(
          author: 'eeeeeeeeeeeeeeee',
          identity: 'sfu-e',
          broker: 'https://broker.example',
          at: 0,
          verified: true,
        ),
        const CallParticipant(
          author: 'me',
          identity: 'sfu-me',
          broker: 'https://broker.example',
          at: 0,
          verified: true,
        ),
      ];

    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('call-moderate')), findsOneWidget);
    await tester.tap(find.byKey(const Key('call-moderate')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('call-mod-eeeeeeeeeeeeeeee')), findsOneWidget);
    // You cannot moderate yourself, so the sheet never lists the account.
    expect(find.byKey(const Key('call-mod-me')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('directive events show standing orders on a participant', (
    tester,
  ) async {
    final api = _api()
      ..activeAccount = 'me'
      ..canModerateResult = true
      ..participantsByChannel['chan'] = <CallParticipant>[
        const CallParticipant(
          author: 'ffffffffffffffff',
          identity: 'sfu-f',
          broker: 'https://broker.example',
          at: 0,
          verified: true,
        ),
      ];

    final session = _session(api);
    await session.start();
    await tester.pumpWidget(_host(session));
    await tester.pumpAndSettle();

    api.events.add(
      Event(
        directive: DirectiveEvent(
          community: 'com',
          channel: 'chan',
          author: 'me',
          target: 'ffffffffffffffff',
          verb: 'mute',
        ),
      ),
    );
    await tester.pump();
    await tester.pump();

    expect(session.verbsFor('ffffffffffffffff'), contains('mute'));
    await tester.longPress(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(find.byTooltip('Unmute'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    session.dispose();
    await api.presenceEvents.close();
    await api.events.close();
  });

  group('chooseVideo', () {
    test('skips a muted publication so a camera off shows no stale frame', () {
      expect(
        chooseVideo(<VideoChoice>[
          (muted: true, video: true, screenShare: false),
        ]),
        isNull,
      );
    });

    test('returns an unmuted camera', () {
      expect(
        chooseVideo(<VideoChoice>[
          (muted: false, video: true, screenShare: false),
        ]),
        0,
      );
    });

    test('prefers an unmuted screen share over the camera', () {
      expect(
        chooseVideo(<VideoChoice>[
          (muted: false, video: true, screenShare: false),
          (muted: false, video: true, screenShare: true),
        ]),
        1,
      );
    });

    test('falls back to the camera when the screen share is muted', () {
      expect(
        chooseVideo(<VideoChoice>[
          (muted: false, video: true, screenShare: false),
          (muted: true, video: true, screenShare: true),
        ]),
        0,
      );
    });

    test('ignores non-video publications', () {
      expect(
        chooseVideo(<VideoChoice>[
          (muted: false, video: false, screenShare: false),
        ]),
        isNull,
      );
    });
  });

  group('call tile sizing', () {
    test('a single participant fills the pane width up to the cap', () {
      final size = CallPanel.callTileSize(
        availableWidth: 400,
        count: 1,
        maxHeight: 800,
      );
      expect(size.width, 400);
      expect(size.height, closeTo(400 * 9 / 16, 0.001));

      // A wide desktop pane stops at maxTileWidth instead of one huge tile.
      final wide = CallPanel.callTileSize(
        availableWidth: 1600,
        count: 1,
        maxHeight: 800,
      );
      expect(wide.width, CallPanel.maxTileWidth);
      expect(wide.height, closeTo(CallPanel.maxTileWidth * 9 / 16, 0.001));
    });

    test('drops a column instead of shrinking below the minimum', () {
      // 3 tiles of 128px would be too narrow, so the layout uses two columns
      // and wraps the third tile onto a second row.
      final size = CallPanel.callTileSize(
        availableWidth: 400,
        count: 3,
        maxHeight: 800,
      );
      expect(size.width, closeTo((400 - CallPanel.tileSpacing) / 2, 0.001));
      expect(size.height, closeTo(size.width * 9 / 16, 0.001));
    });

    test('caps one row at maxColumns so a big roster stays readable', () {
      final size = CallPanel.callTileSize(
        availableWidth: 1000,
        count: 6,
        maxHeight: 900,
      );
      expect(
        size.width,
        closeTo((1000 - 3 * CallPanel.tileSpacing) / 4, 0.001),
      );
    });

    test('bounds the whole grid to the allowed height', () {
      final size = CallPanel.callTileSize(
        availableWidth: 1000,
        count: 6,
        maxHeight: 200,
      );
      // Two rows of at most 100px: the tiles shrink (and narrow) to fit.
      expect(size.height, closeTo(100, 0.001));
      expect(size.width, closeTo(100 * 16 / 9, 0.001));
    });

    test('stays inside a pane narrower than the minimum tile width', () {
      final size = CallPanel.callTileSize(
        availableWidth: 100,
        count: 1,
        maxHeight: 800,
      );
      expect(size.width, 100);
      expect(size.height, closeTo(100 * 9 / 16, 0.001));
    });

    test('no participants means no tile', () {
      expect(
        CallPanel.callTileSize(availableWidth: 400, count: 0, maxHeight: 800),
        Size.zero,
      );
    });
  });

  group('call participant names', () {
    const roster = <String, CallParticipant>{
      'author-a': CallParticipant(
        author: 'author-a',
        identity: 'sfu-a',
        broker: '',
        at: 0,
        verified: false,
      ),
      'author-b': CallParticipant(
        author: 'author-b',
        identity: 'sfu-b',
        broker: '',
        at: 0,
        verified: false,
      ),
    };

    test('maps an SFU identity back to its roster author', () {
      expect(callAuthorForIdentity(roster, 'sfu-b'), 'author-b');
    });

    test('keeps an identity the roster does not know', () {
      expect(callAuthorForIdentity(roster, 'sfu-z'), 'sfu-z');
      expect(callAuthorForIdentity(roster, ''), '');
    });
  });
}
