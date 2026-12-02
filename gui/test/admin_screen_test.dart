import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/admin_screen.dart';
import 'package:concord/features/role_access_screen.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/l10n/app_localizations_en.dart';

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

Widget _host(FakeConcordApi api) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(
    body: AdminScreen(api: api, community: community),
  ),
);

Future<void> _scrollTo(WidgetTester tester, Finder finder) async {
  await tester.scrollUntilVisible(
    finder,
    200,
    scrollable: find.byType(Scrollable).first,
  );
  await tester.pumpAndSettle();
}

/// _revealInDialog scrolls the role dialog's scroll view to [finder]. The
/// dialog grew taller once it gained section spacing and helper text.
Future<void> _revealInDialog(WidgetTester tester, Finder finder) async {
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('owner sees enabled staff controls and Roles v2 attributes', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..roleList = <Role>[
        const Role(
          id: 'role1',
          name: 'Moderator',
          permissions: 1 << 3,
          position: 1,
          color: 0,
          scopeServer: true,
          scopeChannel: '',
          rank: 'V',
          mentionable: true,
        ),
      ];

    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('admin-no-permission')), findsNothing);
    final save = find.byKey(const Key('admin-save-metadata'));
    await _scrollTo(tester, save);
    expect(tester.widget<FilledButton>(save).onPressed, isNotNull);

    final newRole = find.byKey(const Key('admin-new-role'));
    await _scrollTo(tester, newRole);
    expect(tester.widget<TextButton>(newRole).onPressed, isNotNull);
    expect(find.textContaining('Rank (authority order): V'), findsOneWidget);
    expect(find.byIcon(Icons.alternate_email), findsOneWidget);
  });

  testWidgets('non-staff sees locked controls; staff cannot dissolve', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: false,
      );

    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('admin-no-permission')), findsOneWidget);
    final save = find.byKey(const Key('admin-save-metadata'));
    await _scrollTo(tester, save);
    expect(tester.widget<FilledButton>(save).onPressed, isNull);

    final newRole = find.byKey(const Key('admin-new-role'));
    await _scrollTo(tester, newRole);
    expect(tester.widget<TextButton>(newRole).onPressed, isNull);

    final dissolve = find.byKey(const Key('admin-dissolve'));
    await _scrollTo(tester, dissolve);
    expect(tester.widget<ListTile>(dissolve).onTap, isNull);

    // A role manager is staff (so metadata/invites are offered) but still
    // cannot dissolve a community — that is owner-only in the engine.
    api.permissionsResult = const CommunityPermissions(
      permissions: 1 << 0,
      owner: false,
    );
    await tester.pumpWidget(const SizedBox());
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('admin-no-permission')), findsNothing);
    final save2 = find.byKey(const Key('admin-save-metadata'));
    await _scrollTo(tester, save2);
    expect(tester.widget<FilledButton>(save2).onPressed, isNotNull);
    final dissolve2 = find.byKey(const Key('admin-dissolve'));
    await _scrollTo(tester, dissolve2);
    expect(tester.widget<ListTile>(dissolve2).onTap, isNull);
  });

  testWidgets('revoking a created invite removes its row', (tester) async {
    final api = FakeConcordApi();
    final l = AppLocalizationsEn();
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final create = find.widgetWithText(TextButton, l.createLink);
    await _scrollTo(tester, create);
    await tester.tap(create);
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, l.done));
    await tester.pumpAndSettle();
    expect(find.text(api.inviteLink), findsOneWidget);

    await tester.tap(find.byTooltip(l.revoke));
    await tester.pumpAndSettle();

    expect(api.revokedInvites, <(String, String)>[(community.id, 'signer')]);
    expect(find.text(api.inviteLink), findsNothing);
  });

  testWidgets('owner upgrades a legacy community to Roles v2', (tester) async {
    final api = FakeConcordApi()
      ..roleList = const <Role>[
        Role(
          id: 'role1',
          name: 'Moderator',
          permissions: 0,
          position: 1,
          color: 0,
          scopeServer: true,
          scopeChannel: '',
        ),
      ];
    final l = AppLocalizationsEn();
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final upgrade = find.byKey(const Key('admin-upgrade-roles-v2'));
    await _scrollTo(tester, upgrade);
    await tester.tap(upgrade);
    await tester.pumpAndSettle();
    await tester.tap(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.widgetWithText(FilledButton, l.confirm),
      ),
    );
    await tester.pumpAndSettle();

    expect(api.activatedRolesV2, <String>[community.id]);
    expect(find.byKey(const Key('admin-upgrade-roles-v2')), findsNothing);
    expect(find.byKey(const Key('role-access-role1')), findsOneWidget);
  });

  testWidgets('opens role access from a Roles v2 role row', (tester) async {
    final api = FakeConcordApi()
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: true,
        rolesV2: true,
      )
      ..roleList = const <Role>[
        Role(
          id: 'role1',
          name: 'Moderator',
          permissions: 0,
          position: 1,
          color: 0,
          scopeServer: true,
          scopeChannel: '',
          rank: 'V',
        ),
      ];
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final access = find.byKey(const Key('role-access-role1'));
    await _scrollTo(tester, access);
    await tester.tap(access);
    await tester.pumpAndSettle();

    expect(find.byType(RoleAccessScreen), findsOneWidget);
  });

  testWidgets('role color is chosen from the palette', (tester) async {
    final api = FakeConcordApi();
    final l = AppLocalizationsEn();
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final newRole = find.byKey(const Key('admin-new-role'));
    await _scrollTo(tester, newRole);
    await tester.tap(newRole);
    await tester.pumpAndSettle();

    expect(find.text(l.roleColor), findsOneWidget);
    final save = find.descendant(
      of: find.byType(AlertDialog),
      matching: find.widgetWithText(FilledButton, l.save),
    );
    // A role needs a name before it can be saved.
    expect(tester.widget<FilledButton>(save).onPressed, isNull);

    await tester.enterText(find.widgetWithText(TextField, l.name), 'Moderator');
    await tester.pump();
    expect(tester.widget<FilledButton>(save).onPressed, isNotNull);

    await tester.tap(find.byKey(const Key('role-color-EB459E')));
    await tester.pump();
    await tester.tap(save);
    await tester.pumpAndSettle();

    expect(api.upsertedRoles.single.color, 0xEB459E);
  });

  testWidgets('role scope is picked from the channel list', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity[community.id] = const <Channel>[
        Channel(id: 'chan-1', name: 'general', private: false, epoch: 0),
      ];
    final l = AppLocalizationsEn();
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final newRole = find.byKey(const Key('admin-new-role'));
    await _scrollTo(tester, newRole);
    await tester.tap(newRole);
    await tester.pumpAndSettle();

    await tester.enterText(
      find.widgetWithText(TextField, l.name),
      'Channel mod',
    );
    final advanced = find.text(l.roleAdvanced);
    await _revealInDialog(tester, advanced);
    await tester.tap(advanced);
    await tester.pumpAndSettle();
    final scope = find.byKey(const Key('role-scope'));
    await tester.tap(scope);
    await tester.pumpAndSettle();
    await tester.tap(find.text('general').last);
    await tester.pumpAndSettle();
    await tester.tap(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.text(l.save),
      ),
    );
    await tester.pumpAndSettle();

    expect(api.upsertedRoles.single.scopeChannel, 'chan-1');
  });

  testWidgets('role preview follows the name, color, and permissions', (
    tester,
  ) async {
    final api = FakeConcordApi();
    final l = AppLocalizationsEn();
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final newRole = find.byKey(const Key('admin-new-role'));
    await _scrollTo(tester, newRole);
    await tester.tap(newRole);
    await tester.pumpAndSettle();

    final previewName = find.byKey(const Key('role-preview-name'));
    expect(tester.widget<Text>(previewName).data, l.newRole);

    await tester.enterText(find.widgetWithText(TextField, l.name), 'Moderator');
    await tester.tap(find.byKey(const Key('role-color-EB459E')));
    await tester.pump();

    final preview = tester.widget<Text>(previewName);
    expect(preview.data, 'Moderator');
    expect(preview.style?.color, const Color(0xFFEB459E));

    final kick = find.byKey(const Key('perm-kick'));
    await _revealInDialog(tester, kick);
    await tester.tap(kick);
    await tester.pump();
    expect(find.text(l.rolePermissionCount(1)), findsOneWidget);
  });

  testWidgets('role dialog round-trips Roles v2 fields', (tester) async {
    final api = FakeConcordApi()
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: true,
        rolesV2: true,
      );
    final l = AppLocalizationsEn();
    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    final newRole = find.byKey(const Key('admin-new-role'));
    await _scrollTo(tester, newRole);
    await tester.tap(newRole);
    await tester.pumpAndSettle();
    expect(find.byType(AlertDialog), findsOneWidget);
    expect(find.byKey(const Key('role-scope')), findsNothing);

    await tester.enterText(find.widgetWithText(TextField, l.name), 'Moderator');
    final advanced = find.text(l.roleAdvanced);
    await _revealInDialog(tester, advanced);
    await tester.tap(advanced);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('role-scope')), findsNothing);
    await tester.enterText(find.widgetWithText(TextField, l.roleRank), 'V');
    final mentionable = find.widgetWithText(SwitchListTile, l.roleMentionable);
    await _revealInDialog(tester, mentionable);
    await tester.tap(mentionable);
    await tester.pump();
    await tester.tap(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.text(l.save),
      ),
    );
    await tester.pumpAndSettle();

    expect(api.upsertedRoles, hasLength(1));
    final saved = api.upsertedRoles.single;
    expect(saved.name, 'Moderator');
    expect(saved.rank, 'V');
    expect(saved.mentionable, isTrue);
    expect(saved.display, isFalse);
  });
}
