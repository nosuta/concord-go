import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/member_badges.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/role_colors.dart';
import 'package:concord/features/profile_sheet.dart';
import 'package:concord/l10n/app_localizations.dart';

/// showMemberSheet opens the member action sheet for [pubkey]: the same
/// profile header and staff actions the member list shows. Chat avatar taps use
/// it too, so the two entry points cannot drift apart.
///
/// Callers that already hold the folded member data pass it in; otherwise the
/// roles and banlist are read from the engine before the sheet opens, so an
/// action never operates on an empty or stale banlist. [onChanged] refreshes the
/// caller's view after a successful action.
Future<void> showMemberSheet(
  BuildContext context, {
  required ConcordApi api,
  required String community,
  required String pubkey,
  Member? member,
  Profile? profile,
  List<Role>? roles,
  Set<String>? bans,
  Future<void> Function()? onChanged,
}) async {
  if (pubkey.isEmpty) return Future<void>.value();

  // Read the moderation state fresh. The member list's cached roles/banlist can
  // be behind the engine after a sync, and a Ban built from a stale list would
  // drop newer entries.
  late final List<Role> resolvedRoles;
  late final Set<String> resolvedBans;
  try {
    resolvedRoles = await api.roles(community);
    resolvedBans = (await api.banlist(community)).toSet();
  } catch (_) {
    if (roles == null || bans == null) {
      // Without a banlist a Ban/Unban action could overwrite other bans. Fall
      // back to the read-only profile instead of offering that risk.
      if (!context.mounted) return Future<void>.value();
      return showProfileSheet(
        context,
        api: api,
        pubkey: pubkey,
        profile: profile,
        community: community,
      );
    }
    resolvedRoles = roles;
    resolvedBans = bans;
  }

  if (!context.mounted) return Future<void>.value();
  // The member list is paged (first 200) and cached, so it may not contain an
  // author whose name is coloured in chat. Ask the engine for exactly this
  // pubkey — the same lookup chat uses to resolve author roles — instead of
  // falling back to a roleless placeholder from the cached page.
  Member? authoritative;
  try {
    final found = await api.listMembers(community, pubkeys: <String>[pubkey]);
    authoritative = found.where((entry) => entry.pubkey == pubkey).firstOrNull;
  } catch (_) {
    // The folded data below is still usable for display.
  }
  if (!context.mounted) return Future<void>.value();
  final folded = ConcordData.of(api).members.state(community);
  final resolvedMember =
      authoritative ??
      member ??
      folded?.members.where((entry) => entry.pubkey == pubkey).firstOrNull ??
      Member(pubkey: pubkey, present: true, kicked: false);
  final resolvedProfile = profile ?? folded?.profiles[pubkey];
  final banned = resolvedBans.contains(pubkey);
  // Ask the engine which moderation actions this account may apply to this
  // member: each needs its bit *and* strict outrank over the target, so a
  // bit-only check would still offer actions that error. Fail closed.
  var allowed = 0;
  try {
    allowed = await api.canAct(
      community: community,
      target: pubkey,
      bits: PermBits.memberModeration,
    );
  } catch (_) {
    // An unavailable affordance query hides every moderation action.
  }
  // The owner's CanAct exemption makes self-moderation look allowed; the
  // engine would still reject it, so never offer actions on the account itself.
  final isSelf = pubkey == api.activeAccount;
  if (isSelf) allowed = 0;
  // A Banlist removal needs only BAN (CORD-04 §4: strict outrank applies to the
  // members being added), so unbanning does not depend on the target's rank.
  var serverPermissions = const CommunityPermissions(
    permissions: 0,
    owner: false,
  );
  if (banned) {
    try {
      serverPermissions = await api.permissions(community);
    } catch (_) {
      // Fall back to the per-target query below.
    }
  }
  bool can(int bit) => allowed & bit == bit;
  bool canBan = !isSelf &&
      (banned
          ? serverPermissions.can(PermBits.ban) || can(PermBits.ban)
          : can(PermBits.ban));
  if (!context.mounted) return Future<void>.value();
  final l = AppLocalizations.of(context);

  await showModalBottomSheet<void>(
    context: context,
    builder: (sheetContext) => SafeArea(
      child: SingleChildScrollView(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            // The member's profile shown inline (avatar, name, nip05, about,
            // and npub), not behind a second tap.
            Padding(
              padding: const EdgeInsets.fromLTRB(24, 12, 24, 12),
              child: ProfileView(
                api: api,
                pubkey: pubkey,
                profile: resolvedProfile,
                community: community,
                // The same role tint and badges the member list row shows.
                nameColor: memberNameColor(
                  context,
                  resolvedMember,
                  resolvedRoles,
                ),
                badgesBuilder: (badgeContext, resolved) {
                  final bot = resolved?.bot ?? false;
                  final held = badgeRoles(resolvedMember, resolvedRoles);
                  if (!bot && held.isEmpty) return const SizedBox.shrink();
                  return Wrap(
                    alignment: WrapAlignment.center,
                    spacing: 4,
                    runSpacing: 4,
                    children: [
                      if (bot)
                        BotBadge(
                          key: Key('sheet-bot-badge-$pubkey'),
                          label: AppLocalizations.of(badgeContext).bot,
                        ),
                      for (final role in held)
                        RoleBadge(
                          key: Key('sheet-role-badge-$pubkey-${role.id}'),
                          role: role,
                          color: RoleColors.role(role),
                        ),
                    ],
                  );
                },
              ),
            ),
            const Divider(height: 1),
            if (can(PermBits.manageRoles))
              ListTile(
                key: const Key('member-grant-roles'),
                leading: const Icon(Icons.badge_outlined),
                title: Text(l.grantRoles),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _grantRoles(
                    context,
                    api: api,
                    community: community,
                    member: resolvedMember,
                    profile: resolvedProfile,
                    roles: resolvedRoles,
                    onChanged: onChanged,
                  );
                },
              ),
            if (can(PermBits.moderateMembers))
              ListTile(
                key: const Key('member-timeout'),
                leading: const Icon(Icons.schedule),
                title: Text(
                  resolvedMember.timedOut ? l.liftTimeout : l.setTimeout,
                ),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  if (resolvedMember.timedOut) {
                    _setTimeout(
                      context,
                      api: api,
                      community: community,
                      member: resolvedMember,
                      until: 0,
                      onChanged: onChanged,
                    );
                  } else {
                    _setTimeout(
                      context,
                      api: api,
                      community: community,
                      member: resolvedMember,
                      onChanged: onChanged,
                    );
                  }
                },
              ),
            if (can(PermBits.manageNicknames))
              ListTile(
                key: const Key('member-set-nickname'),
                leading: const Icon(Icons.edit_outlined),
                title: Text(l.setNickname),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _setNickname(
                    context,
                    api: api,
                    community: community,
                    member: resolvedMember,
                    onChanged: onChanged,
                  );
                },
              ),
            if (can(PermBits.kick))
              ListTile(
                key: const Key('member-kick'),
                leading: const Icon(Icons.logout),
                title: Text(l.kick),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _kick(
                    context,
                    api: api,
                    community: community,
                    member: resolvedMember,
                    profile: resolvedProfile,
                    onChanged: onChanged,
                  );
                },
              ),
            if (canBan)
              ListTile(
                key: const Key('member-ban'),
                leading: Icon(banned ? Icons.undo : Icons.block),
                title: Text(banned ? l.unban : l.ban),
                onTap: () {
                  Navigator.of(sheetContext).pop();
                  _toggleBan(
                    context,
                    api: api,
                    community: community,
                    member: resolvedMember,
                    banned: banned,
                    bans: resolvedBans,
                    onChanged: onChanged,
                  );
                },
              ),
          ],
        ),
      ),
    ),
  );
}

/// _displayName prefers the profile label, then an npub placeholder.
String _displayName(String pubkey, Profile? profile) {
  final label = profile?.label ?? '';
  return label.isNotEmpty ? label : shortNpub(pubkey);
}

/// _run applies an action and refreshes the caller's view on success. Errors go
/// to the caller's scaffold (not the sheet's, which is already closed).
Future<void> _run(
  BuildContext context,
  Future<void> Function() action,
  String label, {
  Future<void> Function()? onChanged,
}) async {
  try {
    await action();
    await onChanged?.call();
  } catch (error) {
    if (!context.mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(
        content: Text(
          AppLocalizations.of(context).actionFailed(label, '$error'),
        ),
      ),
    );
  }
}

Future<void> _grantRoles(
  BuildContext context, {
  required ConcordApi api,
  required String community,
  required Member member,
  Profile? profile,
  required List<Role> roles,
  Future<void> Function()? onChanged,
}) async {
  final l = AppLocalizations.of(context);
  final selected = <String>{
    // Preserve nothing: Grant replaces the member's roles.
  };
  final result = await showDialog<Set<String>>(
    context: context,
    builder: (dialogContext) => StatefulBuilder(
      builder: (context, setDialogState) => AlertDialog(
        title: Text(l.rolesFor(_displayName(member.pubkey, profile))),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              for (final role in roles)
                CheckboxListTile(
                  value: selected.contains(role.id),
                  title: Text(
                    role.name.isEmpty ? shortHex(role.id) : role.name,
                  ),
                  onChanged: (checked) => setDialogState(() {
                    if (checked ?? false) {
                      selected.add(role.id);
                    } else {
                      selected.remove(role.id);
                    }
                  }),
                ),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(),
            child: Text(l.cancel),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(selected),
            child: Text(l.apply),
          ),
        ],
      ),
    ),
  );
  if (result == null || !context.mounted) return;
  await _run(
    context,
    () => api.grant(
      community: community,
      member: member.pubkey,
      roles: result.toList(),
    ),
    l.grant,
    onChanged: onChanged,
  );
}

/// _prompt asks for one line of text and returns null when cancelled. It backs
/// the Guestbook moderation dialogs (Timeout and Nickname).
Future<String?> _prompt(
  BuildContext context,
  String title,
  String label,
  String initial,
) => showDialog<String>(
  context: context,
  builder: (_) => _PromptDialog(title: title, label: label, initial: initial),
);

Future<void> _setTimeout(
  BuildContext context, {
  required ConcordApi api,
  required String community,
  required Member member,
  int until = -1,
  Future<void> Function()? onChanged,
}) async {
  final l = AppLocalizations.of(context);
  if (until < 0) {
    final value = await _prompt(
      context,
      l.setTimeout,
      l.timeoutUntilSeconds,
      '${member.timeoutUntil}',
    );
    if (value == null || value.isEmpty) return;
    until = int.tryParse(value) ?? 0;
  }
  if (!context.mounted) return;
  await _run(
    context,
    () => api.setTimeout(
      community: community,
      member: member.pubkey,
      until: until,
    ),
    until == 0 ? l.liftTimeout : l.setTimeout,
    onChanged: onChanged,
  );
}

Future<void> _setNickname(
  BuildContext context, {
  required ConcordApi api,
  required String community,
  required Member member,
  Future<void> Function()? onChanged,
}) async {
  final l = AppLocalizations.of(context);
  final name = await _prompt(
    context,
    l.setNickname,
    l.nickname,
    member.nickname,
  );
  if (name == null || !context.mounted) return;
  await _run(
    context,
    () => api.setNickname(
      community: community,
      member: member.pubkey,
      name: name,
    ),
    l.setNickname,
    onChanged: onChanged,
  );
}

Future<void> _kick(
  BuildContext context, {
  required ConcordApi api,
  required String community,
  required Member member,
  Profile? profile,
  Future<void> Function()? onChanged,
}) async {
  final l = AppLocalizations.of(context);
  if (!await _confirm(
    context,
    l.kickConfirm(_displayName(member.pubkey, profile)),
  )) {
    return;
  }
  if (!context.mounted) return;
  await _run(
    context,
    () => api.kick(community: community, member: member.pubkey),
    l.kick,
    onChanged: onChanged,
  );
}

Future<void> _toggleBan(
  BuildContext context, {
  required ConcordApi api,
  required String community,
  required Member member,
  required bool banned,
  required Set<String> bans,
  Future<void> Function()? onChanged,
}) async {
  final l = AppLocalizations.of(context);
  final next = <String>{...bans};
  if (banned) {
    next.remove(member.pubkey);
  } else {
    next.add(member.pubkey);
  }
  await _run(
    context,
    () => api.setBanlist(community: community, members: next.toList()),
    banned ? l.unban : l.ban,
    onChanged: onChanged,
  );
}

Future<bool> _confirm(BuildContext context, String message) async {
  final l = AppLocalizations.of(context);
  final result = await showDialog<bool>(
    context: context,
    builder: (dialogContext) => AlertDialog(
      content: Text(message),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(dialogContext).pop(false),
          child: Text(l.cancel),
        ),
        FilledButton(
          onPressed: () => Navigator.of(dialogContext).pop(true),
          child: Text(l.confirm),
        ),
      ],
    ),
  );
  return result ?? false;
}

/// _PromptDialog owns its TextEditingController so it can dispose it in its
/// own dispose(), after the dialog's pop animation has finished.
class _PromptDialog extends StatefulWidget {
  const _PromptDialog({
    required this.title,
    required this.label,
    required this.initial,
  });

  final String title;
  final String label;
  final String initial;

  @override
  State<_PromptDialog> createState() => _PromptDialogState();
}

class _PromptDialogState extends State<_PromptDialog> {
  late final TextEditingController _controller;

  @override
  void initState() {
    super.initState();
    _controller = TextEditingController(text: widget.initial);
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return AlertDialog(
      title: Text(widget.title),
      content: TextField(
        key: const Key('member-prompt-field'),
        controller: _controller,
        autofocus: true,
        decoration: InputDecoration(labelText: widget.label),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          onPressed: () => Navigator.of(context).pop(_controller.text.trim()),
          child: Text(l.save),
        ),
      ],
    );
  }
}
