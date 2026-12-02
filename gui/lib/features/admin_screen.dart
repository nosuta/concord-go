import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:image_picker/image_picker.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/blossom_media.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/role_access_screen.dart';
import 'package:concord/features/role_colors.dart';
import 'package:concord/l10n/app_localizations.dart';

/// CORD-04 permission bits, by their protocol names.
const Map<String, int> _permissionBits = <String, int>{
  'manage-roles': PermBits.manageRoles,
  'manage-channels': PermBits.manageChannels,
  'manage-metadata': PermBits.manageMetadata,
  'kick': PermBits.kick,
  'ban': PermBits.ban,
  'manage-messages': PermBits.manageMessages,
  'create-invite': PermBits.createInvite,
  'view-audit-log': PermBits.viewAuditLog,
  'mention-everyone': PermBits.mentionEveryone,
  'pin-messages': PermBits.pinMessages,
};

/// _permissionGroups orders the CORD-04 bits into editable categories.
const Map<String, List<String>> _permissionGroups = <String, List<String>>{
  'community': <String>[
    'manage-roles',
    'manage-channels',
    'manage-metadata',
    'create-invite',
    'view-audit-log',
  ],
  'moderation': <String>['kick', 'ban', 'manage-messages', 'mention-everyone'],
  'messages': <String>['pin-messages'],
};

/// AdminScreen groups the staff operations: metadata, roles, invites, and the
/// destructive refound/dissolve actions.
class AdminScreen extends StatefulWidget {
  const AdminScreen({super.key, required this.api, required this.community});

  final ConcordApi api;
  final Community community;

  @override
  State<AdminScreen> createState() => _AdminScreenState();
}

class _AdminScreenState extends State<AdminScreen> {
  late final TextEditingController _name;
  late final TextEditingController _description;
  late final TextEditingController _relays;
  late final TextEditingController _timer;

  // _icon/_banner are the current CORD-02 §6 media pointers (seeded from the
  // community, updated after an upload/clear so the preview reflects the edit).
  MediaRef? _icon;
  MediaRef? _banner;

  List<Role> _roles = const <Role>[];
  List<Channel> _channels = const <Channel>[];
  final List<Invite> _invites = <Invite>[];
  CommunityPermissions _permissions = const CommunityPermissions(
    permissions: 0,
    owner: false,
  );
  bool _busy = false;

  bool get _isStaff =>
      _permissions.owner || _permissions.permissions & PermBits.staff != 0;

  /// _rolesV2 also infers from folded rank keys so a transient permissions
  /// miss does not hide the Roles v2 editor on an already-migrated community.
  bool get _rolesV2 =>
      _permissions.rolesV2 || _roles.any((role) => role.rank.isNotEmpty);

  bool get _canManageRoles => _permissions.can(PermBits.manageRoles);

  @override
  void initState() {
    super.initState();
    final community = widget.community;
    _name = TextEditingController(text: community.name);
    _description = TextEditingController(text: community.description);
    _relays = TextEditingController(text: community.relays.join('\n'));
    _timer = TextEditingController(text: '${community.messageExpiration}');
    _icon = community.icon;
    _banner = community.banner;
    _loadRoles();
    _loadChannels();
    _loadPermissions();
  }

  Future<void> _loadPermissions() async {
    try {
      final permissions = await widget.api.permissions(widget.community.id);
      if (!mounted) return;
      setState(() => _permissions = permissions);
    } catch (_) {
      // Fail closed: staff controls stay hidden until the query succeeds.
    }
  }

  @override
  void dispose() {
    _name.dispose();
    _description.dispose();
    _relays.dispose();
    _timer.dispose();
    super.dispose();
  }

  Future<void> _loadRoles() async {
    try {
      final roles = await widget.api.roles(widget.community.id);
      if (!mounted) return;
      setState(() => _roles = roles);
    } catch (_) {
      // Leave the list empty; a later action surfaces the error.
    }
  }

  Future<void> _loadChannels() async {
    try {
      final channels = await widget.api.listChannels(widget.community.id);
      if (!mounted) return;
      setState(() => _channels = channels);
    } catch (_) {
      // The role scope picker falls back to "whole community" plus any stored
      // channel id, so a failed load never blocks editing.
    }
  }

  Future<void> _run(Future<void> Function() action, String label) async {
    setState(() => _busy = true);
    try {
      await action();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(
            AppLocalizations.of(context).actionFailed(label, '$error'),
          ),
        ),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  List<String> _parseRelays() => _relays.text
      .split(RegExp(r'[\s,]+'))
      .map((relay) => relay.trim())
      .where((relay) => relay.isNotEmpty)
      .toList();

  Future<void> _saveMetadata() {
    return _run(
      () => widget.api.setMetadata(
        community: widget.community.id,
        name: _name.text.trim(),
        description: _description.text.trim(),
        relays: _parseRelays(),
        messageExpiration: int.tryParse(_timer.text.trim()) ?? 0,
      ),
      AppLocalizations.of(context).saveMetadata,
    );
  }

  /// _pickMedia selects an image, uploads it (encrypted) to Blossom, and
  /// republishes the community metadata with the new icon or banner.
  Future<void> _pickMedia({required bool icon}) async {
    final l = AppLocalizations.of(context);
    final XFile? selected;
    try {
      selected = await ImagePicker().pickImage(source: ImageSource.gallery);
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.attachFailed('$error'))));
      }
      return;
    }
    if (selected == null || !mounted) return;
    final file = selected;
    await _run(() async {
      final bytes = await file.readAsBytes();
      final mime = file.mimeType ?? _mimeFor(file.name);
      final ref = await widget.api.uploadMedia(
        contentType: mime,
        data: bytes,
        encrypt: true,
      );
      await widget.api.setCommunityMedia(
        community: widget.community.id,
        icon: icon ? ref : null,
        banner: icon ? null : ref,
      );
      if (mounted) {
        setState(() => icon ? _icon = ref : _banner = ref);
      }
    }, l.setImage);
  }

  /// _removeMedia clears the community's icon or banner.
  Future<void> _removeMedia({required bool icon}) {
    return _run(() async {
      await widget.api.setCommunityMedia(
        community: widget.community.id,
        clearIcon: icon,
        clearBanner: !icon,
      );
      if (mounted) {
        setState(() => icon ? _icon = null : _banner = null);
      }
    }, AppLocalizations.of(context).removeImage);
  }

  String _mimeFor(String name) {
    final dot = name.lastIndexOf('.');
    if (dot < 0) return 'application/octet-stream';
    final mime = mimeFromExt(name.substring(dot + 1));
    return mime.isEmpty ? 'application/octet-stream' : mime;
  }

  /// _mediaRow is the icon/banner picker row: a preview, the label, a Set
  /// button, and a remove button once one is set.
  Widget _mediaRow(AppLocalizations l, {required bool icon}) {
    final ref = icon ? _icon : _banner;
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 4),
      child: Row(
        children: [
          SizedBox(
            width: 48,
            height: 48,
            child: FutureBuilder<Uint8List?>(
              future: CommunityMediaCache.load(ref),
              builder: (context, snapshot) {
                final bytes = snapshot.data;
                if (bytes == null) {
                  return const Icon(Icons.image_outlined);
                }
                return ClipRRect(
                  borderRadius: BorderRadius.circular(8),
                  child: Image.memory(
                    bytes,
                    width: 48,
                    height: 48,
                    fit: BoxFit.cover,
                    gaplessPlayback: true,
                  ),
                );
              },
            ),
          ),
          const SizedBox(width: 12),
          Expanded(child: Text(icon ? l.communityIcon : l.communityBanner)),
          TextButton(
            key: Key(icon ? 'community-icon-set' : 'community-banner-set'),
            onPressed: _busy || !_isStaff ? null : () => _pickMedia(icon: icon),
            child: Text(l.setImage),
          ),
          if (ref != null)
            IconButton(
              key: Key(
                icon ? 'community-icon-remove' : 'community-banner-remove',
              ),
              tooltip: l.removeImage,
              onPressed: _busy || !_isStaff
                  ? null
                  : () => _removeMedia(icon: icon),
              icon: const Icon(Icons.delete_outline),
            ),
        ],
      ),
    );
  }

  Future<void> _editRole([Role? role]) async {
    final l = AppLocalizations.of(context);
    final result = await showDialog<_RoleDraft>(
      context: context,
      builder: (_) =>
          _RoleDialog(role: role, channels: _channels, rolesV2: _rolesV2),
    );
    if (result == null) return;
    await _run(
      () => widget.api.upsertRole(
        community: widget.community.id,
        id: role?.id ?? '',
        name: result.name,
        permissions: result.permissions,
        position: result.position,
        color: result.color,
        scopeChannel: result.scopeChannel,
        rank: result.rank,
        display: result.display,
        mentionable: result.mentionable,
      ),
      l.saveRole,
    );
    await _loadRoles();
  }

  /// _openRoleAccess edits the role's per-channel and per-category overwrites
  /// (Roles v2 only).
  Future<void> _openRoleAccess(Role role) async {
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => RoleAccessScreen(
          api: widget.api,
          community: widget.community,
          role: role,
        ),
      ),
    );
    await _loadRoles();
  }

  /// _upgradeRolesV2 performs the owner-signed one-way migration so rank
  /// roles, channel overwrites, and category inheritance become available.
  Future<void> _upgradeRolesV2() async {
    final l = AppLocalizations.of(context);
    if (!await _confirmDestructive(l.upgradeRolesV2Confirm)) {
      return;
    }
    await _run(() async {
      await widget.api.activateRolesV2(widget.community.id);
      await _loadPermissions();
      await _loadRoles();
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.upgradedRolesV2)));
    }, l.upgradeRolesV2);
  }

  Future<void> _createInvite() async {
    setState(() => _busy = true);
    try {
      final invite = await widget.api.createInvite(
        community: widget.community.id,
      );
      if (!mounted) return;
      setState(() => _invites.insert(0, invite));
      await _showLink(invite.link);
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(
            AppLocalizations.of(context).createInviteFailed('$error'),
          ),
        ),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// _revokeInvite tombstones the link and drops it from the list on success,
  /// so the row disappears without reopening the settings screen.
  Future<void> _revokeInvite(Invite invite) async {
    final l = AppLocalizations.of(context);
    setState(() => _busy = true);
    try {
      await widget.api.revokeInvite(
        community: widget.community.id,
        signer: invite.signer,
      );
      if (!mounted) return;
      setState(
        () => _invites.removeWhere((item) => item.signer == invite.signer),
      );
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.revoke, '$error'))),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _showLink(String link) {
    final l = AppLocalizations.of(context);
    return showDialog<void>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.inviteLink),
        content: SelectableText(link),
        actions: [
          TextButton(
            onPressed: () async {
              await Clipboard.setData(ClipboardData(text: link));
              if (dialogContext.mounted) Navigator.of(dialogContext).pop();
              if (mounted) {
                ScaffoldMessenger.of(
                  context,
                ).showSnackBar(SnackBar(content: Text(l.copied)));
              }
            },
            child: Text(l.copy),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(),
            child: Text(l.done),
          ),
        ],
      ),
    );
  }

  Future<void> _refound() async {
    final l = AppLocalizations.of(context);
    if (!await _confirmDestructive(l.refoundConfirm)) {
      return;
    }
    await _run(() async {
      final epoch = await widget.api.refound(
        community: widget.community.id,
        remove: const <String>[],
      );
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.refoundedAt(epoch))));
      }
    }, l.refound);
  }

  Future<void> _dissolve() async {
    final l = AppLocalizations.of(context);
    if (!await _confirmDestructive(l.dissolveConfirm)) {
      return;
    }
    await _run(() => widget.api.dissolve(widget.community.id), l.dissolve);
  }

  Future<bool> _confirmDestructive(String message) async {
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
            style: FilledButton.styleFrom(
              backgroundColor: Theme.of(context).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.confirm),
          ),
        ],
      ),
    );
    return result ?? false;
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return Scaffold(
      appBar: AppBar(title: Text(l.manage)),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          if (!_isStaff)
            Padding(
              key: const Key('admin-no-permission'),
              padding: const EdgeInsets.only(bottom: 12),
              child: Row(
                children: [
                  Icon(
                    Icons.lock_outline,
                    size: 16,
                    color: Theme.of(context).colorScheme.error,
                  ),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      l.requiresPermission,
                      style: TextStyle(
                        color: Theme.of(context).colorScheme.error,
                      ),
                    ),
                  ),
                ],
              ),
            ),
          _section(l.metadata),
          TextField(
            controller: _name,
            decoration: InputDecoration(labelText: l.name),
          ),
          const SizedBox(height: 8),
          TextField(
            controller: _description,
            decoration: InputDecoration(labelText: l.description),
            maxLines: 2,
          ),
          const SizedBox(height: 8),
          TextField(
            controller: _relays,
            decoration: InputDecoration(labelText: l.relaysOnePerLine),
            maxLines: 3,
          ),
          const SizedBox(height: 8),
          TextField(
            controller: _timer,
            keyboardType: TextInputType.number,
            decoration: InputDecoration(labelText: l.disappearingMessages),
          ),
          const SizedBox(height: 8),
          _mediaRow(l, icon: true),
          _mediaRow(l, icon: false),
          const SizedBox(height: 8),
          Align(
            alignment: Alignment.centerRight,
            child: FilledButton(
              key: const Key('admin-save-metadata'),
              onPressed: _busy || !_isStaff ? null : _saveMetadata,
              child: Text(l.save),
            ),
          ),
          const Divider(height: 32),
          _section(l.roles),
          for (final role in _roles)
            ListTile(
              key: Key('role-${role.id}'),
              contentPadding: EdgeInsets.zero,
              title: Row(
                children: [
                  Expanded(
                    child: Text(
                      role.name.isEmpty ? shortHex(role.id) : role.name,
                    ),
                  ),
                  if (role.mentionable)
                    const Icon(Icons.alternate_email, size: 16),
                ],
              ),
              subtitle: Text(
                role.rank.isEmpty
                    ? l.roleSubtitle(
                        role.position,
                        _permNames(l, role.permissions),
                      )
                    : '${l.roleSubtitle(role.position, _permNames(l, role.permissions))} · ${l.roleRank}: ${role.rank}',
              ),
              trailing: _rolesV2
                  ? IconButton(
                      key: Key('role-access-${role.id}'),
                      tooltip: l.roleAccess,
                      icon: const Icon(Icons.shield_outlined),
                      onPressed: _busy ? null : () => _openRoleAccess(role),
                    )
                  : null,
              onTap: _busy || !_canManageRoles ? null : () => _editRole(role),
            ),
          Align(
            alignment: Alignment.centerLeft,
            child: TextButton.icon(
              key: const Key('admin-new-role'),
              onPressed: _busy || !_canManageRoles ? null : () => _editRole(),
              icon: const Icon(Icons.add),
              label: Text(l.newRole),
            ),
          ),
          if (_permissions.owner && !_rolesV2)
            ListTile(
              key: const Key('admin-upgrade-roles-v2'),
              contentPadding: EdgeInsets.zero,
              leading: const Icon(Icons.upgrade),
              title: Text(l.upgradeRolesV2),
              subtitle: Text(l.upgradeRolesV2Subtitle),
              onTap: _busy ? null : _upgradeRolesV2,
            ),
          const Divider(height: 32),
          _section(l.invites),
          for (final invite in _invites)
            ListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(shortHex(invite.signer)),
              subtitle: Text(
                invite.link,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
              ),
              trailing: IconButton(
                icon: const Icon(Icons.delete_outline),
                tooltip: l.revoke,
                onPressed: _busy || !_isStaff
                    ? null
                    : () => _revokeInvite(invite),
              ),
              onTap: () => _showLink(invite.link),
            ),
          Align(
            alignment: Alignment.centerLeft,
            child: TextButton.icon(
              onPressed: _busy || !_isStaff ? null : _createInvite,
              icon: const Icon(Icons.link),
              label: Text(l.createLink),
            ),
          ),
          const Divider(height: 32),
          _section(l.dangerZone),
          ListTile(
            key: const Key('admin-refound'),
            contentPadding: EdgeInsets.zero,
            leading: const Icon(Icons.autorenew),
            title: Text(l.refound),
            subtitle: Text(l.refoundSubtitle),
            onTap: _busy || !_isStaff ? null : _refound,
          ),
          ListTile(
            key: const Key('admin-dissolve'),
            contentPadding: EdgeInsets.zero,
            leading: Icon(
              Icons.block,
              color: Theme.of(context).colorScheme.error,
            ),
            title: Text(l.dissolve),
            subtitle: Text(l.dissolveSubtitle),
            onTap: _busy || !_permissions.owner ? null : _dissolve,
          ),
        ],
      ),
    );
  }

  Widget _section(String title) => Padding(
    padding: const EdgeInsets.only(bottom: 8),
    child: Text(title, style: Theme.of(context).textTheme.titleMedium),
  );
}

/// _permLabel maps a CORD-04 protocol permission name to its localized label.
String _permLabel(AppLocalizations l, String name) {
  switch (name) {
    case 'manage-roles':
      return l.permManageRoles;
    case 'manage-channels':
      return l.permManageChannels;
    case 'manage-metadata':
      return l.permManageMetadata;
    case 'kick':
      return l.permKick;
    case 'ban':
      return l.permBan;
    case 'manage-messages':
      return l.permManageMessages;
    case 'create-invite':
      return l.permCreateInvite;
    case 'view-audit-log':
      return l.permViewAuditLog;
    case 'mention-everyone':
      return l.permMentionEveryone;
    case 'pin-messages':
      return l.permPinMessages;
    default:
      return name;
  }
}

/// _permHint explains what a CORD-04 permission allows in plain language.
String _permHint(AppLocalizations l, String name) {
  switch (name) {
    case 'manage-roles':
      return l.permManageRolesHint;
    case 'manage-channels':
      return l.permManageChannelsHint;
    case 'manage-metadata':
      return l.permManageMetadataHint;
    case 'kick':
      return l.permKickHint;
    case 'ban':
      return l.permBanHint;
    case 'manage-messages':
      return l.permManageMessagesHint;
    case 'create-invite':
      return l.permCreateInviteHint;
    case 'view-audit-log':
      return l.permViewAuditLogHint;
    case 'mention-everyone':
      return l.permMentionEveryoneHint;
    case 'pin-messages':
      return l.permPinMessagesHint;
    default:
      return '';
  }
}

String _permGroupLabel(AppLocalizations l, String group) {
  switch (group) {
    case 'community':
      return l.rolePermGroupCommunity;
    case 'moderation':
      return l.rolePermGroupModeration;
    case 'messages':
      return l.rolePermGroupMessages;
    default:
      return group;
  }
}

String _permNames(AppLocalizations l, int permissions) {
  final names = <String>[];
  _permissionBits.forEach((name, bit) {
    if (permissions & bit != 0) names.add(_permLabel(l, name));
  });
  return names.isEmpty ? l.noPermissions : names.join(', ');
}

/// _RoleDraft is the editable subset of a role.
class _RoleDraft {
  const _RoleDraft({
    required this.name,
    required this.permissions,
    required this.position,
    required this.color,
    required this.scopeChannel,
    required this.rank,
    required this.display,
    required this.mentionable,
  });

  final String name;
  final int permissions;
  final int position;
  final int color;
  final String scopeChannel;
  final String rank;
  final bool display;
  final bool mentionable;
}

class _RoleDialog extends StatefulWidget {
  const _RoleDialog({
    this.role,
    this.channels = const <Channel>[],
    this.rolesV2 = false,
  });

  final Role? role;
  final List<Channel> channels;
  final bool rolesV2;

  @override
  State<_RoleDialog> createState() => _RoleDialogState();
}

class _RoleDialogState extends State<_RoleDialog> {
  late final TextEditingController _name;
  late final TextEditingController _position;
  late final TextEditingController _rank;
  late bool _display;
  late bool _mentionable;
  late int _permissions;
  late int _color;
  late String _scope;

  @override
  void initState() {
    super.initState();
    final role = widget.role;
    _name = TextEditingController(text: role?.name ?? '')
      ..addListener(_onNameChanged);
    _position = TextEditingController(text: '${role?.position ?? 1}');
    _rank = TextEditingController(text: role?.rank ?? '');
    _display = role?.display ?? false;
    _mentionable = role?.mentionable ?? false;
    _permissions = role?.permissions ?? 0;
    _color = role?.color ?? 0;
    _scope = role?.scopeChannel ?? '';
  }

  @override
  void dispose() {
    _name
      ..removeListener(_onNameChanged)
      ..dispose();
    _position.dispose();
    _rank.dispose();
    super.dispose();
  }

  /// _onNameChanged re-evaluates the Save button, which needs a non-empty name.
  void _onNameChanged() {
    if (mounted) setState(() {});
  }

  int get _allPermissions =>
      _permissionBits.values.fold(0, (all, bit) => all | bit);

  int get _permissionCount => _permissionBits.entries
      .where((entry) => _permissions & entry.value != 0)
      .length;

  /// _positionValue keeps the legacy position valid: 0 belongs to the owner.
  int get _positionValue {
    final parsed = int.tryParse(_position.text.trim()) ?? 1;
    return parsed < 1 ? 1 : parsed;
  }

  /// _preview shows how the role's name and color will read in the member
  /// list while the dialog is still open.
  Widget _preview(AppLocalizations l) {
    final theme = Theme.of(context);
    final name = _name.text.trim();
    final color = name.isEmpty
        ? RoleColors.roleless
        : _color != 0
        ? Color(0xFF000000 | _color)
        : RoleColors.automatic(name);
    final details = <String>[
      if (_rank.text.trim().isNotEmpty) '${l.roleRank}: ${_rank.text.trim()}',
      if (_permissions != 0) l.rolePermissionCount(_permissionCount),
    ];
    if (details.isEmpty) details.add(l.noPermissions);
    return Container(
      key: const Key('role-preview'),
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: theme.colorScheme.surfaceContainerHighest,
        borderRadius: BorderRadius.circular(8),
      ),
      child: Row(
        children: [
          Container(
            width: 10,
            height: 10,
            decoration: BoxDecoration(color: color, shape: BoxShape.circle),
          ),
          const SizedBox(width: 10),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  name.isEmpty ? l.newRole : name,
                  key: const Key('role-preview-name'),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.titleSmall?.copyWith(
                    color: color,
                    fontWeight: FontWeight.w600,
                  ),
                ),
                const SizedBox(height: 2),
                Text(
                  details.join(' · '),
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: theme.colorScheme.onSurfaceVariant,
                  ),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  Widget _permissionGroupTitle(String title) => Padding(
    padding: const EdgeInsets.only(top: 12, bottom: 2),
    child: Text(
      title,
      style: Theme.of(context).textTheme.labelMedium?.copyWith(
        color: Theme.of(context).colorScheme.onSurfaceVariant,
        fontWeight: FontWeight.w600,
      ),
    ),
  );

  Widget _sectionTitle(String title) => Padding(
    padding: const EdgeInsets.only(top: 16, bottom: 4),
    child: Text(title, style: Theme.of(context).textTheme.titleSmall),
  );

  /// _colorOptions lists the selectable role colors: the automatic (0) entry
  /// first, the fixed palette, and any custom value already stored on the role
  /// so editing another field does not silently change its color.
  List<int> get _colorOptions {
    final options = <int>[
      0,
      for (final color in RoleColors.palette) color.toARGB32() & 0xFFFFFF,
    ];
    if (_color != 0 && !options.contains(_color)) options.insert(1, _color);
    return options;
  }

  /// _colorSwatch renders one selectable role color. 0 means "automatic":
  /// [RoleColors] derives a stable palette color from the role's name.
  Widget _colorSwatch(BuildContext context, int rgb) {
    final l = AppLocalizations.of(context);
    final scheme = Theme.of(context).colorScheme;
    final selected = _color == rgb;
    final color = rgb == 0 ? null : Color(0xFF000000 | rgb);
    final hex = rgb.toRadixString(16).padLeft(6, '0').toUpperCase();
    return Tooltip(
      message: color == null ? l.roleColorAuto : '#$hex',
      child: InkWell(
        key: Key('role-color-$hex'),
        customBorder: const CircleBorder(),
        onTap: () => setState(() => _color = rgb),
        child: Container(
          width: 36,
          height: 36,
          decoration: BoxDecoration(
            shape: BoxShape.circle,
            color: color ?? scheme.surfaceContainerHighest,
            border: Border.all(
              color: selected ? scheme.onSurface : scheme.outlineVariant,
              width: selected ? 3 : 1,
            ),
          ),
          child: selected
              ? Icon(
                  Icons.check,
                  size: 18,
                  color: color == null
                      ? scheme.onSurfaceVariant
                      : color.computeLuminance() > 0.5
                      ? Colors.black
                      : Colors.white,
                )
              : color == null
              ? Icon(
                  Icons.auto_awesome,
                  size: 18,
                  color: scheme.onSurfaceVariant,
                )
              : null,
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    // Keep a role's stored channel visible even when it is no longer in the
    // community's channel list (deleted or not yet synced).
    final hasStoredChannel =
        _scope.isNotEmpty &&
        !widget.channels.any((channel) => channel.id == _scope);
    final canSave = _name.text.trim().isNotEmpty;
    return AlertDialog(
      title: Text(widget.role == null ? l.newRole : l.editRole),
      content: SizedBox(
        width: 420,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              _preview(l),
              const SizedBox(height: 16),
              TextField(
                controller: _name,
                autofocus: widget.role == null,
                decoration: InputDecoration(labelText: l.name),
              ),
              _sectionTitle(l.roleColor),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: [
                  for (final rgb in _colorOptions) _colorSwatch(context, rgb),
                ],
              ),
              ExpansionTile(
                key: const Key('role-advanced'),
                tilePadding: EdgeInsets.zero,
                childrenPadding: const EdgeInsets.only(top: 4, bottom: 4),
                shape: const Border(),
                collapsedShape: const Border(),
                dense: true,
                title: Text(l.roleAdvanced),
                subtitle: Text(
                  widget.rolesV2 ? l.roleAdvancedV2Hint : l.roleAdvancedHint,
                ),
                children: [
                  if (widget.rolesV2)
                    TextField(
                      controller: _rank,
                      onChanged: (_) => setState(() {}),
                      decoration: InputDecoration(
                        labelText: l.roleRank,
                        helperText: l.roleRankHint,
                      ),
                    )
                  else ...[
                    DropdownButtonFormField<String>(
                      key: const Key('role-scope'),
                      initialValue: _scope,
                      isExpanded: true,
                      decoration: InputDecoration(labelText: l.roleScope),
                      items: <DropdownMenuItem<String>>[
                        DropdownMenuItem(
                          value: '',
                          child: Text(l.roleScopeServer),
                        ),
                        if (hasStoredChannel)
                          DropdownMenuItem(
                            value: _scope,
                            child: Text(shortHex(_scope)),
                          ),
                        for (final channel in widget.channels)
                          DropdownMenuItem(
                            value: channel.id,
                            child: Text(
                              channel.name.isEmpty
                                  ? shortHex(channel.id)
                                  : channel.name,
                              overflow: TextOverflow.ellipsis,
                            ),
                          ),
                      ],
                      onChanged: (value) =>
                          setState(() => _scope = value ?? ''),
                    ),
                    const SizedBox(height: 12),
                    TextField(
                      controller: _position,
                      keyboardType: TextInputType.number,
                      inputFormatters: <TextInputFormatter>[
                        FilteringTextInputFormatter.digitsOnly,
                      ],
                      decoration: InputDecoration(
                        labelText: l.position,
                        helperText: l.rolePositionHint,
                      ),
                    ),
                  ],
                ],
              ),
              _sectionTitle(l.members),
              SwitchListTile(
                dense: true,
                contentPadding: EdgeInsets.zero,
                value: _display,
                title: Text(l.roleDisplay),
                onChanged: (value) => setState(() => _display = value),
              ),
              SwitchListTile(
                dense: true,
                contentPadding: EdgeInsets.zero,
                value: _mentionable,
                title: Text(l.roleMentionable),
                onChanged: (value) => setState(() => _mentionable = value),
              ),
              Row(
                children: [
                  Expanded(child: _sectionTitle(l.rolePermissions)),
                  TextButton(
                    onPressed: _permissions == _allPermissions
                        ? null
                        : () => setState(() => _permissions = _allPermissions),
                    child: Text(l.selectAll),
                  ),
                  TextButton(
                    onPressed: _permissions == 0
                        ? null
                        : () => setState(() => _permissions = 0),
                    child: Text(l.clearAll),
                  ),
                ],
              ),
              for (final group in _permissionGroups.entries) ...[
                _permissionGroupTitle(_permGroupLabel(l, group.key)),
                for (final name in group.value)
                  CheckboxListTile(
                    key: Key('perm-$name'),
                    dense: true,
                    contentPadding: EdgeInsets.zero,
                    value: _permissions & _permissionBits[name]! != 0,
                    title: Text(_permLabel(l, name)),
                    subtitle: Text(_permHint(l, name)),
                    onChanged: (checked) => setState(() {
                      final bit = _permissionBits[name]!;
                      if (checked ?? false) {
                        _permissions |= bit;
                      } else {
                        _permissions &= ~bit;
                      }
                    }),
                  ),
              ],
            ],
          ),
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          onPressed: canSave
              ? () => Navigator.of(context).pop(
                  _RoleDraft(
                    name: _name.text.trim(),
                    permissions: _permissions,
                    position: _positionValue,
                    color: _color,
                    scopeChannel: _scope,
                    rank: _rank.text.trim(),
                    display: _display,
                    mentionable: _mentionable,
                  ),
                )
              : null,
          child: Text(l.save),
        ),
      ],
    );
  }
}
