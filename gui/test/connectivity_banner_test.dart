import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/connectivity_banner.dart';
import 'package:concord/l10n/app_localizations.dart';

Widget _wrap(Widget child) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(body: child),
);

void main() {
  testWidgets('shows the offline banner and reconnects on tap', (tester) async {
    var reconnects = 0;
    await tester.pumpWidget(
      _wrap(
        ConnectivityBanner(
          status: const SyncStatus(
            droppedEvents: 0,
            running: <String, bool>{},
            relays: <RelayState>[RelayState(url: 'wss://a', connected: false)],
          ),
          onReconnect: () async {
            reconnects++;
          },
        ),
      ),
    );

    expect(find.text('Offline'), findsOneWidget);
    await tester.tap(find.byKey(const Key('connectivity-reconnect')));
    await tester.pumpAndSettle();
    expect(reconnects, 1);
  });

  testWidgets('counts down a cooling relay instead of looking hung', (
    tester,
  ) async {
    final until = DateTime.now().add(const Duration(minutes: 4));
    await tester.pumpWidget(
      _wrap(
        ConnectivityBanner(
          status: SyncStatus(
            droppedEvents: 0,
            running: <String, bool>{},
            relays: <RelayState>[
              RelayState(
                url: 'wss://a',
                connected: false,
                cooldownUntil: until.millisecondsSinceEpoch ~/ 1000,
              ),
            ],
          ),
          onReconnect: () async {},
        ),
      ),
    );

    // A relay that failed to connect is skipped for the cooldown; the banner
    // says when the automatic retry happens.
    expect(find.textContaining('Retrying in about'), findsOneWidget);
    expect(find.text('Offline'), findsOneWidget);
  });

  testWidgets('keeps the generic hint when no relay is cooling down', (
    tester,
  ) async {
    await tester.pumpWidget(
      _wrap(
        ConnectivityBanner(
          status: const SyncStatus(
            droppedEvents: 0,
            running: <String, bool>{},
            relays: <RelayState>[RelayState(url: 'wss://a', connected: false)],
          ),
          onReconnect: () async {},
        ),
      ),
    );

    expect(find.textContaining('Retrying in about'), findsNothing);
    expect(
      find.text('No relay is connected. New messages may not arrive.'),
      findsOneWidget,
    );
  });

  testWidgets('renders nothing when a relay is connected', (tester) async {
    await tester.pumpWidget(
      _wrap(
        ConnectivityBanner(
          status: const SyncStatus(
            droppedEvents: 0,
            running: <String, bool>{},
            relays: <RelayState>[RelayState(url: 'wss://a', connected: true)],
          ),
          onReconnect: () async {},
        ),
      ),
    );

    expect(find.text('Offline'), findsNothing);
    expect(find.byKey(const Key('connectivity-reconnect')), findsNothing);
  });

  testWidgets('renders nothing while status is unknown', (tester) async {
    await tester.pumpWidget(
      _wrap(ConnectivityBanner(status: null, onReconnect: () async {})),
    );

    expect(find.text('Offline'), findsNothing);
  });
}
