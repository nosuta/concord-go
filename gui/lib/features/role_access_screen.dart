import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/permission_overwrite_dialog.dart';
import 'package:concord/features/role_colors.dart';
import 'package:concord/l10n/app_localizations.dart';

/// RoleAccessScreen is the role-centric view of CORD-04 §8 overwrites: pick a
/// channel or category and allow/deny permissions for one server role. Category
/// entries apply to channels that sync to that Category (vsk 17).
class RoleAccessScreen extends StatefulWidget {
  const RoleAccessScreen({
    super.key,
    required this.api,
    required this.community,
    required this.role,
  });

  final ConcordApi api;
  final Community community;
  final Role role;

  @override
  State<RoleAccessScreen> createState() => _RoleAccessScreenState();
}

class _RoleAccessScreenState extends State<RoleAccessScreen> {
  List<Channel> _channels = const <Channel>[];
  List<Category> _categories = const <Category>[];
  List<OverwriteScope> _scopes = const <OverwriteScope>[];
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
      final channels = await widget.api.listChannels(widget.community.id);
      final scopes = await widget.api.allOverwrites(widget.community.id);
      if (!mounted) return;
      setState(() {
        _channels = channels;
        _categories = widget.api.categoriesFor(widget.community.id);
        _scopes = scopes;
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

  ChannelOverwrite? _overwrite(String scope) {
    for (final group in _scopes) {
      if (group.scope != scope) continue;
      for (final overwrite in group.overwrites) {
        if (overwrite.kind == 'role' && overwrite.target == widget.role.id) {
          return overwrite;
        }
      }
    }
    return null;
  }

  String _summary(AppLocalizations l, String scope) {
    final overwrite = _overwrite(scope);
    if (overwrite == null || (overwrite.allow == 0 && overwrite.deny == 0)) {
      return l.noPermissionOverride;
    }
    final allow = overwriteBitCount(overwrite.allow);
    final deny = overwriteBitCount(overwrite.deny);
    return '${l.overwriteAllow}: $allow · ${l.overwriteDeny}: $deny';
  }

  String _categoryName(String id) {
    for (final category in _categories) {
      if (category.id == id) {
        return category.name.isEmpty ? shortHex(category.id) : category.name;
      }
    }
    return shortHex(id);
  }

  String _channelScope(Channel channel) =>
      channel.syncCategory.isNotEmpty ? channel.syncCategory : channel.id;

  Future<void> _editScope(String scope, String title) async {
    final existing = _overwrite(scope);
    final result = await showPermissionOverwriteDialog(
      context,
      title: title,
      color: RoleColors.role(widget.role),
      allow: existing?.allow ?? 0,
      deny: existing?.deny ?? 0,
    );
    if (result == null || !mounted) return;
    try {
      await widget.api.setChannelOverwrite(
        community: widget.community.id,
        channel: scope,
        scope: scope,
        kind: 'role',
        target: widget.role.id,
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
    final roleColor = RoleColors.role(widget.role);
    return Scaffold(
      appBar: AppBar(title: Text(l.roleAccess)),
      body: _loading
          ? LoadingStatus(label: l.loadingRoles)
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
                Row(
                  children: [
                    Container(
                      width: 12,
                      height: 12,
                      decoration: BoxDecoration(
                        color: roleColor,
                        shape: BoxShape.circle,
                      ),
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Text(
                        widget.role.name.isEmpty
                            ? shortHex(widget.role.id)
                            : widget.role.name,
                        style: theme.textTheme.titleMedium?.copyWith(
                          color: roleColor,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 8),
                Text(
                  l.roleAccessHint,
                  style: theme.textTheme.bodyMedium?.copyWith(
                    color: theme.colorScheme.onSurfaceVariant,
                  ),
                ),
                const SizedBox(height: 16),
                Text(l.roleAccessChannels, style: theme.textTheme.titleSmall),
                if (_channels.isEmpty)
                  Text(
                    l.roleAccessNoChannels,
                    style: theme.textTheme.bodySmall?.copyWith(
                      color: theme.colorScheme.onSurfaceVariant,
                    ),
                  ),
                for (final channel in _channels)
                  ListTile(
                    key: Key('role-access-channel-${channel.id}'),
                    contentPadding: EdgeInsets.zero,
                    leading: const Icon(Icons.tag),
                    title: Text(channel.displayName),
                    subtitle: Text(
                      channel.syncCategory.isNotEmpty
                          ? '${l.roleAccessInherits(_categoryName(channel.syncCategory))} · ${_summary(l, _channelScope(channel))}'
                          : _summary(l, _channelScope(channel)),
                    ),
                    trailing: const Icon(Icons.chevron_right),
                    onTap: () => _editScope(
                      _channelScope(channel),
                      channel.syncCategory.isNotEmpty
                          ? _categoryName(channel.syncCategory)
                          : channel.displayName,
                    ),
                  ),
                const Divider(),
                Text(l.roleAccessCategories, style: theme.textTheme.titleSmall),
                if (_categories.isEmpty)
                  Text(
                    l.roleAccessNoCategories,
                    style: theme.textTheme.bodySmall?.copyWith(
                      color: theme.colorScheme.onSurfaceVariant,
                    ),
                  ),
                for (final category in _categories)
                  ListTile(
                    key: Key('role-access-category-${category.id}'),
                    contentPadding: EdgeInsets.zero,
                    leading: const Icon(Icons.folder_outlined),
                    title: Text(
                      category.name.isEmpty
                          ? shortHex(category.id)
                          : category.name,
                    ),
                    subtitle: Text(_summary(l, category.id)),
                    trailing: const Icon(Icons.chevron_right),
                    onTap: () => _editScope(
                      category.id,
                      category.name.isEmpty
                          ? shortHex(category.id)
                          : category.name,
                    ),
                  ),
              ],
            ),
    );
  }
}
