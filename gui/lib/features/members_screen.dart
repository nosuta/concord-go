import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/members_panel.dart';
import 'package:concord/l10n/app_localizations.dart';

/// MembersScreen is the standalone, full-screen memberlist: a [MembersPanel]
/// with a title. The app shell embeds [MembersPanel] directly instead.
class MembersScreen extends StatelessWidget {
  const MembersScreen({super.key, required this.api, required this.community});

  final ConcordApi api;
  final Community community;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: Text(AppLocalizations.of(context).members)),
      body: MembersPanel(api: api, community: community),
    );
  }
}
