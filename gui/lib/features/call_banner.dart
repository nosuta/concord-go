import 'dart:async';

import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/call_session.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/l10n/app_localizations.dart';

/// CallBanner tells a channel's readers that a call is happening there and lets
/// them join with one tap. CORD-07 presence is public, so who is in the call is
/// known before joining.
///
/// The banner is a plain view: the app shell owns the call, so [onJoin] starts
/// or joins it there. It seeds from the engine's roster snapshot and then
/// follows the channel's presence stream, resolving the members' kind-0 names
/// through [CallProfiles] — the same resolution the in-call panel uses.
class CallBanner extends StatefulWidget {
  const CallBanner({
    super.key,
    required this.api,
    required this.community,
    required this.channel,
    required this.onJoin,
  });

  final ConcordApi api;
  final Community community;
  final Channel channel;

  /// onJoin joins the channel's call (starting one is the same user action).
  final VoidCallback onJoin;

  /// How many names the label lists before it summarizes the rest.
  static const int maxNames = 3;

  @override
  State<CallBanner> createState() => _CallBannerState();
}

class _CallBannerState extends State<CallBanner> {
  /// The members currently in the call (author pubkeys).
  final Set<String> _authors = <String>{};

  late final CallProfiles _profiles = CallProfiles(
    api: widget.api,
    community: widget.community,
    isActive: (author) => _authors.contains(author),
  );

  StreamSubscription<Presence>? _presence;

  /// Presence events that arrived while the roster snapshot was in flight. They
  /// are replayed on top of the snapshot so the banner does not resurrect a
  /// member who already left or miss one who joined meanwhile.
  final List<Presence> _buffered = <Presence>[];
  bool _seeding = true;

  @override
  void initState() {
    super.initState();
    _profiles.addListener(_onProfilesChanged);
    _presence = widget.api
        .presence(community: widget.community.id, channel: widget.channel.id)
        .listen(_onPresence, onError: (_) {});
    _seed();
  }

  @override
  void dispose() {
    _presence?.cancel();
    _profiles.removeListener(_onProfilesChanged);
    _profiles.dispose();
    super.dispose();
  }

  void _onProfilesChanged() {
    if (mounted) setState(() {});
  }

  Future<void> _seed() async {
    List<CallParticipant> roster;
    try {
      roster = await widget.api.callParticipants(
        community: widget.community.id,
        channel: widget.channel.id,
      );
    } catch (_) {
      roster = const <CallParticipant>[];
    }
    if (!mounted) return;
    setState(() {
      _authors.addAll(roster.map((participant) => participant.author));
      for (final presence in _buffered) {
        _apply(presence);
      }
      _buffered.clear();
      _seeding = false;
    });
    _profiles.resolve(_authors);
  }

  void _onPresence(Presence presence) {
    // The per-channel stream is already filtered server-side; the channel check
    // keeps a shared test stream honest.
    if (presence.channel.isNotEmpty && presence.channel != widget.channel.id) {
      return;
    }
    if (_seeding) {
      _buffered.add(presence);
      return;
    }
    final changed = presence.joined
        ? _authors.add(presence.author)
        : _authors.remove(presence.author);
    if (!changed) return;
    setState(() {});
    if (presence.joined) _profiles.resolve(<String>[presence.author]);
  }

  void _apply(Presence presence) {
    if (presence.joined) {
      _authors.add(presence.author);
    } else {
      _authors.remove(presence.author);
    }
  }

  /// _label names who is in the call: one member, up to [CallBanner.maxNames],
  /// or the first few plus a count so a large call stays one line.
  String _label(AppLocalizations l) {
    final names = <String>[
      for (final author in _authors)
        authorLabel(author, _profiles.resolved[author]).name,
    ]..sort();
    if (names.length == 1) return l.callInProgressOne(names.first);
    if (names.length <= CallBanner.maxNames) {
      return l.callInProgressNames(names.join(l.listSeparator));
    }
    return l.callInProgressMore(
      names.take(CallBanner.maxNames).join(l.listSeparator),
      names.length - CallBanner.maxNames,
    );
  }

  @override
  Widget build(BuildContext context) {
    if (_authors.isEmpty) return const SizedBox.shrink();
    final l = AppLocalizations.of(context);
    final scheme = Theme.of(context).colorScheme;
    // Joining is a CORD-04 §8 CONNECT write; without it the banner still tells
    // the reader that a call is happening, but offers no action.
    final canJoin = widget.channel.canInChannel(PermBits.connect);
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 12, 12, 0),
      child: Material(
        key: const Key('call-banner'),
        color: scheme.secondaryContainer,
        borderRadius: BorderRadius.circular(AppTheme.radius),
        child: InkWell(
          key: const Key('call-banner-join'),
          onTap: canJoin ? widget.onJoin : null,
          borderRadius: BorderRadius.circular(AppTheme.radius),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(12, 8, 12, 8),
            child: Row(
              children: [
                Icon(Icons.call, size: 18, color: scheme.onSecondaryContainer),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    _label(l),
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                    style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                      color: scheme.onSecondaryContainer,
                    ),
                  ),
                ),
                if (canJoin) ...[
                  const SizedBox(width: 8),
                  Text(
                    l.joinCall,
                    style: Theme.of(context).textTheme.labelLarge?.copyWith(
                      color: scheme.primary,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }
}
