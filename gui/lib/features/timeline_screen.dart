import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/call_banner.dart';
import 'package:concord/features/call_panel.dart';
import 'package:concord/features/call_session.dart';
import 'package:concord/features/members_screen.dart';
import 'package:concord/features/timeline_view.dart';
import 'package:concord/l10n/app_localizations.dart';

/// TimelineScreen is the standalone, full-screen channel view: a [TimelineView]
/// with a title and an inline CORD-07 call area (GUI-35). The app shell embeds
/// [TimelineView] directly instead. Unlike the shell, this screen has no
/// account bar, so it owns its call session locally.
class TimelineScreen extends StatefulWidget {
  const TimelineScreen({
    super.key,
    required this.api,
    required this.community,
    required this.channel,
  });

  final ConcordApi api;
  final Community community;
  final Channel channel;

  @override
  State<TimelineScreen> createState() => _TimelineScreenState();
}

class _TimelineScreenState extends State<TimelineScreen> {
  CallSession? _call;

  /// _callMaximized gives the call the whole body below the app bar, matching
  /// the app shell's focused call view.
  bool _callMaximized = false;

  @override
  void dispose() {
    _call?.dispose();
    super.dispose();
  }

  void _openCall() {
    if (_call != null) return;
    final session = CallSession(
      api: widget.api,
      community: widget.community,
      channel: widget.channel,
      localizations: () => AppLocalizations.of(context),
    );
    setState(() {
      _call = session;
      _callMaximized = false;
    });
    session.start();
  }

  Future<void> _leaveCall() async {
    final session = _call;
    if (session == null) return;
    await session.leave();
    session.dispose();
    if (!mounted) return;
    setState(() {
      _call = null;
      _callMaximized = false;
    });
  }

  void _toggleCallMaximized() {
    setState(() => _callMaximized = !_callMaximized);
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final inCall = _call != null;
    return Scaffold(
      appBar: AppBar(
        title: Text(widget.channel.displayName),
        // Icon order mirrors the wide content header: Call, then Members at the
        // right edge (GUI-39). The Call icon doubles as the leave affordance
        // while a call is active (GUI-38).
        actions: [
          IconButton(
            key: const Key('call-toggle'),
            icon: Icon(
              inCall ? Icons.call_end : Icons.call,
              color: inCall ? Theme.of(context).colorScheme.error : null,
            ),
            tooltip: inCall ? l.leaveCall : l.call,
            onPressed: inCall ? () => _leaveCall() : _openCall,
          ),
          IconButton(
            icon: const Icon(Icons.people_outline),
            tooltip: l.members,
            onPressed: () {
              Navigator.of(context).push(
                MaterialPageRoute<void>(
                  builder: (_) => MembersScreen(
                    api: widget.api,
                    community: widget.community,
                  ),
                ),
              );
            },
          ),
        ],
      ),
      body: Column(
        children: [
          if (_call != null)
            if (_callMaximized)
              Expanded(
                child: CallPanel(
                  key: ValueKey('call-${widget.channel.id}'),
                  session: _call!,
                  maximized: true,
                  onToggleMaximize: _toggleCallMaximized,
                ),
              )
            else
              CallPanel(
                key: ValueKey('call-${widget.channel.id}'),
                session: _call!,
                onToggleMaximize: _toggleCallMaximized,
              )
          else
            // Someone else's call in this channel: name them and offer to join.
            CallBanner(
              key: ValueKey('call-banner-${widget.channel.id}'),
              api: widget.api,
              community: widget.community,
              channel: widget.channel,
              onJoin: _openCall,
            ),
          if (!(_call != null && _callMaximized))
            Expanded(
              child: TimelineView(
                key: ValueKey(widget.channel.id),
                api: widget.api,
                community: widget.community,
                channel: widget.channel,
              ),
            ),
        ],
      ),
    );
  }
}
