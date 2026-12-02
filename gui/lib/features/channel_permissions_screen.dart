import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/permission_overwrite_dialog.dart';
import 'package:concord/features/role_colors.dart';
import 'package:concord/l10n/app_localizations.dart';

/// ChannelPermissionsScreen edits one Channel's CORD-04 §8 overwrites. Server
/// roles provide the baseline; each role (and @everyone) can allow or deny
/// channel bits for this Channel alone. The screen is only offered on Roles v2
/// communities, where per-channel differences are expressed this way instead
/// of legacy channel-scoped roles.
class ChannelPermissionsScreen extends StatefulWidget {
  const ChannelPermissionsScreen({
    super.key,
    required this.api,
    required this.community,
    required this.channel,
  });

  final ConcordApi api;
  final Community community;
  final Channel channel;

  @override
  State<ChannelPermissionsScreen> createState() =>
      _ChannelPermissionsScreenState();
}

class _ChannelPermissionsScreenState extends State<ChannelPermissionsScreen> {
  List<Role> _roles = const <Role>[];
  List<ChannelOverwrite> _overwrites = const <ChannelOverwrite>[];
  String _scope = '';
  bool _loading = true;
  String? _error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final roles = await widget.api.roles(widget.community.id);
      final overwrites = await widget.api.channelOverwrites(
        community: widget.community.id,
        channel: widget.channel.id,
      );
      if (!mounted) return;
      setState(() {
        _roles = roles.where((role) => !role.deleted).toList();
        _overwrites = overwrites.overwrites;
        _scope = overwrites.scope;
        _loading = false;
      });
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _error = '$error';
        _loading = false;
      });
    }
  }

  ChannelOverwrite? _overwrite(String kind, String target) {
    for (final overwrite in _overwrites) {
      if (overwrite.kind == kind && overwrite.target == target) {
        return overwrite;
      }
    }
    return null;
  }

  String _summary(AppLocalizations l, ChannelOverwrite? overwrite) {
    if (overwrite == null || (overwrite.allow == 0 && overwrite.deny == 0)) {
      return l.noPermissionOverride;
    }
    final allow = overwriteBitCount(overwrite.allow);
    final deny = overwriteBitCount(overwrite.deny);
    return '${l.overwriteAllow}: $allow · ${l.overwriteDeny}: $deny';
  }

  Future<void> _edit({
    required String kind,
    required String target,
    required String title,
    Color? color,
  }) async {
    final existing = _overwrite(kind, target);
    final result = await showPermissionOverwriteDialog(
      context,
      title: title,
      color: color,
      allow: existing?.allow ?? 0,
      deny: existing?.deny ?? 0,
    );
    if (result == null || !mounted) return;
    try {
      await widget.api.setChannelOverwrite(
        community: widget.community.id,
        channel: widget.channel.id,
        kind: kind,
        target: target,
        allow: result.allow,
        deny: result.deny,
      );
      if (!mounted) return;
      await _load();
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.actionFailed(l.save, '$error'))));
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Scaffold(
      appBar: AppBar(title: Text(l.channelPermissions)),
      body: _loading
          ? LoadingStatus(label: l.loadingPermissions)
          : _error != null
          ? Center(
              child: Padding(
                padding: const EdgeInsets.all(24),
                child: Text(_error!),
              ),
            )
          : ListView(
              padding: const EdgeInsets.all(16),
              children: [
                Text(
                  l.channelPermissionsHint,
                  style: theme.textTheme.bodyMedium?.copyWith(
                    color: theme.colorScheme.onSurfaceVariant,
                  ),
                ),
                if (_scope.isNotEmpty && _scope != widget.channel.id)
                  Padding(
                    padding: const EdgeInsets.only(top: 8),
                    child: Text(
                      l.channelPermissionsSynced,
                      style: theme.textTheme.bodySmall?.copyWith(
                        color: theme.colorScheme.onSurfaceVariant,
                      ),
                    ),
                  ),
                const SizedBox(height: 12),
                ListTile(
                  key: const Key('overwrite-everyone'),
                  contentPadding: EdgeInsets.zero,
                  leading: const Icon(Icons.public),
                  title: Text(l.overwriteEveryone),
                  subtitle: Text(_summary(l, _overwrite('everyone', ''))),
                  trailing: const Icon(Icons.chevron_right),
                  onTap: () => _edit(
                    kind: 'everyone',
                    target: '',
                    title: l.overwriteEveryone,
                  ),
                ),
                const Divider(),
                Padding(
                  padding: const EdgeInsets.only(bottom: 4),
                  child: Text(l.roles, style: theme.textTheme.titleSmall),
                ),
                if (_roles.isEmpty)
                  Text(
                    l.noPermissionOverride,
                    style: theme.textTheme.bodySmall?.copyWith(
                      color: theme.colorScheme.onSurfaceVariant,
                    ),
                  ),
                for (final role in _roles)
                  ListTile(
                    key: Key('overwrite-role-${role.id}'),
                    contentPadding: EdgeInsets.zero,
                    leading: Container(
                      width: 10,
                      height: 10,
                      decoration: BoxDecoration(
                        color: RoleColors.role(role),
                        shape: BoxShape.circle,
                      ),
                    ),
                    title: Text(
                      role.name.isEmpty ? shortHex(role.id) : role.name,
                      style: TextStyle(color: RoleColors.role(role)),
                    ),
                    subtitle: Text(_summary(l, _overwrite('role', role.id))),
                    trailing: const Icon(Icons.chevron_right),
                    onTap: () => _edit(
                      kind: 'role',
                      target: role.id,
                      title: role.name.isEmpty ? shortHex(role.id) : role.name,
                      color: RoleColors.role(role),
                    ),
                  ),
              ],
            ),
    );
  }
}
