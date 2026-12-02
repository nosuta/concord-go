// End-to-end smoke test for the Concord GUI.
//
// It boots the real app — Go engine through the godash bridge — with an empty
// relay set so the whole flow runs offline and deterministically: generate an
// identity, create a community, create a channel, send a message, and confirm
// it appears. A screenshot is captured at each step.
//
// Runs are headless on the Web `web-server` device (never -d chrome, never a
// desktop device): Flutter serves the app and ChromeDriver drives headless
// Chrome against it, writing the screenshots to build/screenshots/. The app
// needs COOP/COEP for OPFS:
//
//   chromedriver --port=4444 &
//   flutter drive \
//     --driver=test_driver/integration_test.dart \
//     --target=integration_test/offline_smoke_test.dart \
//     -d web-server --browser-name=chrome --web-port=8080 \
//     --web-header=Cross-Origin-Opener-Policy=same-origin \
//     --web-header=Cross-Origin-Embedder-Policy=require-corp
//
// Debug the GUI through this test (breakpoints/logging/extra steps) rather than
// running the app interactively; see gui/README.md.
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/hover_menu.dart';

import 'support/harness.dart';

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  testWidgets('offline smoke: identity, community, channel, message', (
    tester,
  ) async {
    forceEnglish(tester);
    await resetAppState();

    // The real engine, but with no relays: everything stays local.
    await bootApp(tester, api: ConcordApi(relays: const <String>[]));

    // 1. Onboarding: generate a fresh identity.
    await pumpUntil(tester, find.byKey(const Key('onboarding-generate')));
    await screenshot(tester, '01-onboarding');
    await tapWhenReady(tester, find.byKey(const Key('onboarding-generate')));

    // 2. Workspace: a signed-in account with no communities lands on the Inbox
    // view (GUI-77). Communities are created from the rail's add entry.
    await pumpUntil(
      tester,
      find.byKey(const Key('rail-add-community')),
      timeout: const Duration(seconds: 60),
      reason: 'Inbox workspace',
    );
    await settle(tester);
    await screenshot(tester, '02-workspace-empty');

    // 3. Create a community from the rail add menu; the shell switches straight
    // into it. Genesis already created a "general" channel.
    final communityName = 'IT-${DateTime.now().millisecondsSinceEpoch}';
    await tapWhenReady(tester, find.byKey(const Key('rail-add-community')));
    await pumpUntil(tester, find.byKey(const Key('rail-add-create')));
    await settle(tester);
    await tapWhenReady(tester, find.byKey(const Key('rail-add-create')));
    await pumpUntil(tester, find.byKey(const Key('prompt-input')));
    await settle(tester);
    await tester.enterText(
      find.byKey(const Key('prompt-input')),
      communityName,
    );
    await tapWhenReady(tester, find.byKey(const Key('prompt-confirm')));
    await pumpUntil(
      tester,
      find.byKey(const Key('channel-new')),
      timeout: const Duration(seconds: 60),
      reason: 'channel list after create',
    );
    await openSidebarIfNeeded(tester);
    await waitVisible(tester, find.byKey(const Key('channel-new')));
    await settle(tester);
    await screenshot(tester, '03-community-created');

    // 4. Create a second, distinct channel.
    const channelName = 'random';
    await tapWhenReady(tester, find.byKey(const Key('channel-new')));
    await pumpUntil(tester, find.byKey(const Key('channel-name-input')));
    await settle(tester);
    await tester.enterText(
      find.byKey(const Key('channel-name-input')),
      channelName,
    );
    await tapWhenReady(tester, find.byKey(const Key('channel-create-confirm')));
    await openSidebarIfNeeded(tester);
    await pumpUntil(
      tester,
      find.widgetWithText(ListTile, channelName),
      timeout: const Duration(seconds: 60),
      reason: 'new channel in the list',
    );
    await settle(tester);
    await screenshot(tester, '05-channel-created');

    // 5. Open the channel and send a message.
    await openSidebarIfNeeded(tester);
    await tapWhenReady(tester, find.widgetWithText(ListTile, channelName));
    await pumpUntil(
      tester,
      find.byKey(const Key('timeline-input')),
      timeout: const Duration(seconds: 60),
      reason: 'timeline',
    );
    await waitVisible(tester, find.byKey(const Key('timeline-input')));
    await settle(tester);
    await screenshot(tester, '06-timeline-empty');

    const message = 'hello from integration_test';
    await tester.enterText(find.byKey(const Key('timeline-input')), message);
    // Web/desktop is a pointer-keyboard platform: the composer has no on-screen
    // send button (GUI-55), Enter (the text-input action) sends instead. Touch
    // platforms tap the button. Tapping `timeline-send` on Web times out
    // because the widget is never built.
    if (isPointerKeyboardPlatform()) {
      await tester.testTextInput.receiveAction(TextInputAction.done);
    } else {
      await tapWhenReady(tester, find.byKey(const Key('timeline-send')));
    }
    await pumpUntil(
      tester,
      find.text(message),
      timeout: const Duration(seconds: 60),
      reason: 'sent message in the timeline',
    );
    await settle(tester);
    await screenshot(tester, '07-timeline-message');

    expect(find.text(message), findsOneWidget);
  });
}

/// openSidebarIfNeeded opens the app shell's channel drawer when the channel
/// list is off-screen (narrow layout); on the wide layout the sidebar is always
/// visible, so it is a no-op.
Future<void> openSidebarIfNeeded(WidgetTester tester) async {
  if (find.byKey(const Key('channel-new')).evaluate().isNotEmpty) return;
  final menu = find.byIcon(Icons.menu);
  if (menu.evaluate().isEmpty) return;
  await tapWhenReady(tester, menu);
  await tester.pumpAndSettle();
}
