import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/admin_screen.dart';
import 'package:concord/features/channel_sidebar.dart';
import 'package:concord/features/members_screen.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/timeline_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

/// ChannelListScreen is the standalone, full-screen channel list: a
/// [ChannelSidebar] with an app bar. The app shell embeds [ChannelSidebar]
/// directly instead.
class ChannelListScreen extends StatefulWidget {
  const ChannelListScreen({
    super.key,
    required this.api,
    required this.community,
  });

  final ConcordApi api;
  final Community community;

  @override
  State<ChannelListScreen> createState() => _ChannelListScreenState();
}

class _ChannelListScreenState extends State<ChannelListScreen> {
  String? _openChannelId;
  // _permissions gates the staff entry point. It fails closed until loaded so
  // a non-staff member never sees community settings.
  CommunityPermissions _permissions = const CommunityPermissions(
    permissions: 0,
    owner: false,
  );

  @override
  void initState() {
    super.initState();
    _loadPermissions();
  }

  Future<void> _loadPermissions() async {
    try {
      final permissions = await widget.api.permissions(widget.community.id);
      if (!mounted) return;
      setState(() => _permissions = permissions);
    } catch (_) {
      // Leave the staff entry hidden.
    }
  }

  Future<void> _openChannel(Channel channel) async {
    setState(() => _openChannelId = channel.id);
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => TimelineScreen(
          api: widget.api,
          community: widget.community,
          channel: channel,
        ),
      ),
    );
    if (mounted) setState(() => _openChannelId = null);
  }

  void _openMembers() {
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) =>
            MembersScreen(api: widget.api, community: widget.community),
      ),
    );
  }

  void _openAdmin() {
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) =>
            AdminScreen(api: widget.api, community: widget.community),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return Scaffold(
      appBar: AppBar(
        title: Text(widget.community.displayName),
        actions: [
          IconButton(
            icon: const Icon(Icons.people_outline),
            tooltip: l.members,
            onPressed: _openMembers,
          ),
          if (_permissions.isStaff)
            IconButton(
              icon: const Icon(Icons.admin_panel_settings_outlined),
              tooltip: l.manage,
              onPressed: _openAdmin,
            ),
        ],
      ),
      body: ChannelSidebar(
        api: widget.api,
        community: widget.community,
        selectedChannelId: _openChannelId,
        onSelect: _openChannel,
      ),
    );
  }
}
