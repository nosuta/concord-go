import 'dart:async';
import 'dart:math' as math;

import 'package:material_ui/material_ui.dart';
import 'package:livekit_client/livekit_client.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/call_session.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';

/// CallPanel is the inline CORD-07 call area shown at the top of the message
/// pane (GUI-35). It is a pure view over the app-shell-owned [CallSession]:
/// mounting or unmounting it never starts or stops the call, so navigating away
/// from the channel keeps the call alive. The account-bar status is the other
/// view of the same session.
///
/// Tapping anywhere on the call view asks the shell to maximize it (the shell
/// owns the pane layout, so it can give the call the whole content area while
/// keeping the content header). Tapping again restores the inline strip.
///
/// Moderation is a sheet rather than a per-participant list under the call:
/// pointer platforms show a floating moderation icon over the call view, touch
/// platforms open the sheet on a long press. Both surfaces exclude the active
/// account, which cannot moderate itself.
class CallPanel extends StatelessWidget {
  const CallPanel({
    super.key,
    required this.session,
    required this.onToggleMaximize,
    this.maximized = false,
  });

  final CallSession session;

  /// onToggleMaximize maximizes the call view, or restores it when [maximized].
  /// The shell decides the resulting layout.
  final VoidCallback onToggleMaximize;

  /// maximized is true while the shell renders the call over the whole content
  /// pane instead of in the strip above the timeline.
  final bool maximized;

  @override
  Widget build(BuildContext context) {
    final touch = !isPointerKeyboardPlatform();
    return Card(
      key: Key(maximized ? 'call-panel-maximized' : 'call-panel'),
      margin: EdgeInsets.fromLTRB(12, 12, 12, maximized ? 12 : 0),
      clipBehavior: Clip.antiAlias,
      child: GestureDetector(
        key: const Key('call-view'),
        behavior: HitTestBehavior.opaque,
        onTap: onToggleMaximize,
        // Touch has no hover, so a long press is the only way to reach the
        // moderation sheet without a visible button taking space in the call.
        onLongPress: touch
            ? () {
                if (callHasModerationTargets(session)) {
                  unawaited(showCallModerationSheet(context, session));
                }
              }
            : null,
        child: _CallSurface(
          session: session,
          maximized: maximized,
          onModerate: () =>
              unawaited(showCallModerationSheet(context, session)),
        ),
      ),
    );
  }

  /// tileSpacing is the gap between video tiles.
  static const double tileSpacing = 8;

  /// minTileWidth keeps a tile readable before the layout drops a column.
  static const double minTileWidth = 140;

  /// maxTileWidth stops a single participant from filling a very wide pane.
  static const double maxTileWidth = 640;

  /// maximizedTileWidth lets the focused call view use a much larger tile.
  static const double maximizedTileWidth = 1280;

  /// maxColumns caps one row so a big roster gets big tiles, not thin strips.
  static const int maxColumns = 4;

  /// maxGridHeightShare bounds the inline tile grid to a share of the window, so
  /// growing the call with the screen never swallows the chat below it.
  static const double maxGridHeightShare = 0.4;

  /// callTileSize sizes the video tiles from the space the pane offers. Tiles
  /// are 16:9, as many per row as fit at [minTileWidth] (at most [maxColumns]),
  /// and grow up to [maxTileWidth] — so a desktop window gets a real call view
  /// instead of the fixed 120x84 stamps, while a phone still fits them.
  /// [maxHeight] (the allowed grid height) shrinks the tiles when several rows
  /// would otherwise overflow it. Pure, so the scaling rules are testable
  /// without a LiveKit room.
  @visibleForTesting
  static Size callTileSize({
    required double availableWidth,
    required int count,
    required double maxHeight,
    double maxTileWidth = CallPanel.maxTileWidth,
  }) {
    if (count <= 0) return Size.zero;
    final width = availableWidth.isFinite
        ? math.min(availableWidth, maxTileWidth * maxColumns)
        : minTileWidth;
    var columns = math.min(count, maxColumns);
    var tileWidth = _tileWidth(width, columns);
    while (columns > 1 && tileWidth < minTileWidth) {
      columns--;
      tileWidth = _tileWidth(width, columns);
    }
    final lower = math.min(minTileWidth, width);
    tileWidth = tileWidth.clamp(lower, maxTileWidth);
    final rows = (count / columns).ceil();
    final maxTileHeight = maxHeight > 0 ? maxHeight / rows : double.infinity;
    var tileHeight = tileWidth * 9 / 16;
    if (tileHeight > maxTileHeight) {
      tileHeight = maxTileHeight;
      tileWidth = tileHeight * 16 / 9;
    }
    return Size(tileWidth, tileHeight);
  }

  static double _tileWidth(double available, int columns) =>
      (available - tileSpacing * (columns - 1)) / columns;
}

/// _CallSurface paints one call: header, media grid, and media controls. It is
/// shared by the inline strip and the maximized pane so both show identical
/// state; only the tile sizing differs.
class _CallSurface extends StatelessWidget {
  const _CallSurface({
    required this.session,
    required this.maximized,
    required this.onModerate,
  });

  final CallSession session;
  final bool maximized;
  final VoidCallback onModerate;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return ListenableBuilder(
      listenable: session,
      builder: (context, _) {
        final participants = _participants();
        final canModerate = callHasModerationTargets(session);
        return Stack(
          children: [
            Padding(
              padding: const EdgeInsets.all(12),
              child: Column(
                mainAxisSize: maximized ? MainAxisSize.max : MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  _header(context, l, canModerate),
                  if (session.joinError != null || session.error != null)
                    Padding(
                      padding: const EdgeInsets.only(top: 8),
                      child: Text(
                        session.joinError ?? session.error!,
                        style: TextStyle(
                          color: Theme.of(context).colorScheme.error,
                        ),
                      ),
                    ),
                  const SizedBox(height: 8),
                  if (maximized)
                    Expanded(child: _grid(context, l, participants, fill: true))
                  else
                    _grid(context, l, participants, fill: false),
                  const SizedBox(height: 8),
                  // CORD-04 §8: connecting without SPEAK is a listen-only
                  // seat. The microphone control is hidden and the session
                  // never publishes audio.
                  if (!session.canSpeak)
                    Padding(
                      padding: const EdgeInsets.only(bottom: 8),
                      child: Text(
                        l.callListenOnly,
                        key: const Key('call-listen-only'),
                        style: Theme.of(context).textTheme.bodySmall?.copyWith(
                          color: AppTheme.muted(context),
                        ),
                      ),
                    ),
                  _controls(context, l),
                ],
              ),
            ),
            if (canModerate && isPointerKeyboardPlatform())
              Positioned(top: 4, right: 4, child: _moderateButton(context, l)),
          ],
        );
      },
    );
  }

  /// _header names the call and leaves room for the floating moderation icon.
  Widget _header(BuildContext context, AppLocalizations l, bool canModerate) {
    final reserve = canModerate && isPointerKeyboardPlatform() ? 40.0 : 0.0;
    return Padding(
      padding: EdgeInsets.only(right: reserve),
      child: Row(
        children: [
          const Icon(Icons.call, size: 18),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              l.callWithChannel(session.channel.displayName),
              style: Theme.of(context).textTheme.titleSmall,
              overflow: TextOverflow.ellipsis,
            ),
          ),
          if (session.connecting || session.busy)
            const SizedBox(
              height: 16,
              width: 16,
              child: CircularProgressIndicator(strokeWidth: 2),
            ),
        ],
      ),
    );
  }

  /// _grid lays out the participant tiles. The inline strip caps the grid to a
  /// share of the window height; the maximized pane lets the grid use all the
  /// space between the header and the controls.
  Widget _grid(
    BuildContext context,
    AppLocalizations l,
    List<Participant> participants, {
    required bool fill,
  }) {
    if (participants.isEmpty) {
      return Text(
        l.noOneInCall,
        key: const Key('call-no-participants'),
        style: Theme.of(context).textTheme.bodySmall,
      );
    }
    return LayoutBuilder(
      builder: (context, constraints) {
        final availableWidth = constraints.maxWidth.isFinite
            ? constraints.maxWidth
            : CallPanel.minTileWidth;
        final availableHeight = fill && constraints.maxHeight.isFinite
            ? constraints.maxHeight
            : MediaQuery.sizeOf(context).height * CallPanel.maxGridHeightShare;
        final size = CallPanel.callTileSize(
          availableWidth: availableWidth,
          count: participants.length,
          maxHeight: availableHeight,
          maxTileWidth: fill
              ? CallPanel.maximizedTileWidth
              : CallPanel.maxTileWidth,
        );
        final tiles = Wrap(
          spacing: CallPanel.tileSpacing,
          runSpacing: CallPanel.tileSpacing,
          children: [
            for (final participant in participants)
              _participantTile(context, participant, size),
          ],
        );
        return fill ? Center(child: tiles) : tiles;
      },
    );
  }

  /// _participants is the LiveKit roster: the local participant plus every
  /// remote participant the SFU reports.
  List<Participant> _participants() {
    final room = session.room;
    return <Participant>[
      if (room?.localParticipant != null) room!.localParticipant!,
      ...?room?.remoteParticipants.values,
    ];
  }

  /// _controls renders the microphone / camera toggles. Pointer platforms add a
  /// screen-share toggle; touch platforms instead offer a front/back camera
  /// switch (screen sharing is unsupported on mobile).
  Widget _controls(BuildContext context, AppLocalizations l) {
    final touch = !isPointerKeyboardPlatform();
    return Row(
      mainAxisAlignment: maximized
          ? MainAxisAlignment.center
          : MainAxisAlignment.start,
      children: [
        if (session.canSpeak)
          IconButton.filledTonal(
            key: const Key('call-mic'),
            tooltip: l.microphone,
            isSelected: session.microphoneEnabled,
            onPressed: () {
              FocusManager.instance.primaryFocus?.unfocus();
              session.setMicrophoneEnabled(!session.microphoneEnabled);
            },
            icon: Icon(session.microphoneEnabled ? Icons.mic : Icons.mic_off),
          ),
        if (session.canSpeak) const SizedBox(width: 8),
        if (session.canVideo)
          IconButton.filledTonal(
            key: const Key('call-camera'),
            tooltip: l.camera,
            isSelected: session.cameraEnabled,
            onPressed: () {
              FocusManager.instance.primaryFocus?.unfocus();
              session.setCameraEnabled(!session.cameraEnabled);
            },
            icon: Icon(
              session.cameraEnabled ? Icons.videocam : Icons.videocam_off,
            ),
          ),
        if (session.canVideo) const SizedBox(width: 8),
        if (touch && session.canVideo)
          IconButton.filledTonal(
            key: const Key('call-switch-camera'),
            tooltip: l.switchCamera,
            // Switching only makes sense while the camera is live.
            onPressed: session.cameraEnabled
                ? () {
                    FocusManager.instance.primaryFocus?.unfocus();
                    session.switchCamera();
                  }
                : null,
            icon: const Icon(Icons.cameraswitch),
          )
        else if (!touch && session.canVideo)
          IconButton.filledTonal(
            key: const Key('call-screenshare'),
            tooltip: l.screenShare,
            isSelected: session.screenShareEnabled,
            onPressed: () {
              FocusManager.instance.primaryFocus?.unfocus();
              session.setScreenShareEnabled(!session.screenShareEnabled);
            },
            icon: const Icon(Icons.screen_share),
          ),
      ],
    );
  }

  /// _moderateButton is the desktop entry point into the moderation sheet. It
  /// floats over the call view so moderation does not take a roster row.
  Widget _moderateButton(BuildContext context, AppLocalizations l) {
    return IconButton(
      key: const Key('call-moderate'),
      tooltip: l.moderate,
      onPressed: onModerate,
      icon: const Icon(Icons.admin_panel_settings, size: 18),
      style: IconButton.styleFrom(
        backgroundColor: AppTheme.callScrim,
        foregroundColor: AppTheme.onCallScrim,
        minimumSize: const Size(32, 32),
        padding: EdgeInsets.zero,
        tapTargetSize: MaterialTapTargetSize.shrinkWrap,
      ),
    );
  }

  Widget _participantTile(
    BuildContext context,
    Participant participant,
    Size size,
  ) {
    final video = _firstVideo(participant);
    final isLocal = participant == session.room?.localParticipant;
    final scheme = Theme.of(context).colorScheme;
    final l = AppLocalizations.of(context);
    // Outline the active speaker so it is obvious who is talking. The room
    // emits ActiveSpeakersChangedEvent whenever this flips, and LiveKitCall
    // forwards it as a notification that rebuilds the panel.
    final speaking = participant.isSpeaking;
    // The SFU identity is the broker handle, not the author key: resolve it
    // through the CORD-07 presence roster so the tile shows the same known
    // name and avatar instead of an npub.
    final author = isLocal
        ? session.api.activeAccount
        : _authorFor(participant.identity);
    final profile = session.profiles[author];
    final name = authorLabel(author, profile).name;
    return AnimatedContainer(
      duration: const Duration(milliseconds: 150),
      width: size.width,
      height: size.height,
      decoration: BoxDecoration(
        color: scheme.surfaceContainerHighest,
        borderRadius: BorderRadius.circular(8),
        border: Border.all(
          color: speaking ? scheme.primary : Colors.transparent,
          width: 2,
        ),
      ),
      clipBehavior: Clip.antiAlias,
      child: Stack(
        fit: StackFit.expand,
        children: [
          if (video != null)
            VideoTrackRenderer(video)
          else
            Center(
              child: author.isEmpty
                  ? Icon(Icons.person, color: scheme.onSurfaceVariant)
                  : UserAvatar(
                      pubkey: author,
                      profile: profile,
                      // Scale the fallback avatar with the tile so a large
                      // screen does not show a tiny avatar in a big frame.
                      radius: (size.shortestSide * 0.2).clamp(14.0, 44.0),
                    ),
            ),
          Align(
            alignment: Alignment.bottomLeft,
            child: Container(
              padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 2),
              color: AppTheme.callScrim,
              child: Text(
                isLocal ? l.you : name,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  color: AppTheme.onCallScrim,
                  fontSize: (size.height * 0.075).clamp(11.0, 16.0),
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }

  /// _authorFor maps an SFU identity to the member pubkey the presence roster
  /// reports for it, so a tile can use the profile the chat already resolved.
  /// An identity the roster does not know is used as-is (that is what the label
  /// falls back to).
  String _authorFor(String identity) =>
      callAuthorForIdentity(session.participants, identity);

  /// _firstVideo picks the video track to render for a participant (GUI-36).
  /// An active screen share wins over the camera, so the local tile shows what
  /// is being shared instead of the camera publication (which is created first
  /// and would otherwise always be returned). A muted publication is skipped:
  /// a camera switched off must fall back to the placeholder instead of
  /// freezing on its last frame (the track survives the mute).
  VideoTrack? _firstVideo(Participant participant) {
    final publications = participant.trackPublications.values.toList();
    final index = chooseVideo(<VideoChoice>[
      for (final publication in publications)
        (
          muted: publication.muted,
          video: publication.kind == TrackType.VIDEO,
          screenShare: publication.isScreenShare,
        ),
    ]);
    if (index == null) return null;
    final track = publications[index].track;
    return track is VideoTrack ? track : null;
  }
}

/// callModerationActions is the subset of CORD-07 §7 verbs the active account
/// may apply to [author]. It is the single rule the sheet and the icon use.
@visibleForTesting
List<String> callModerationActions(CallSession session, String author) =>
    <String>[
      if (session.canModerate(author, 'mute')) 'mute',
      if (session.canModerate(author, 'deafen')) 'deafen',
      if (session.canModerate(author, 'disconnect')) 'disconnect',
    ];

/// callHasModerationTargets reports whether the active account may moderate
/// somebody else in the call. The active account is excluded: moderating
/// yourself is meaningless, and the old per-participant menu listed it anyway.
@visibleForTesting
bool callHasModerationTargets(CallSession session) {
  final me = session.api.activeAccount;
  return session.participants.values.any(
    (participant) =>
        participant.author != me &&
        callModerationActions(session, participant.author).isNotEmpty,
  );
}

/// showCallModerationSheet opens the CORD-07 §7 moderation bottom sheet. It
/// lists the other participants (never the active account) with the verbs the
/// account is allowed to apply.
Future<void> showCallModerationSheet(
  BuildContext context,
  CallSession session,
) {
  return showModalBottomSheet<void>(
    context: context,
    useRootNavigator: true,
    showDragHandle: true,
    isScrollControlled: true,
    builder: (_) => _CallModerationSheet(session: session),
  );
}

class _CallModerationSheet extends StatelessWidget {
  const _CallModerationSheet({required this.session});

  final CallSession session;

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: session,
      builder: (context, _) {
        final l = AppLocalizations.of(context);
        final me = session.api.activeAccount;
        final targets =
            <CallParticipant>[
              for (final participant in session.participants.values)
                if (participant.author != me &&
                    callModerationActions(
                      session,
                      participant.author,
                    ).isNotEmpty)
                  participant,
            ]..sort(
              (a, b) => authorLabel(a.author, session.profiles[a.author]).name
                  .compareTo(
                    authorLabel(b.author, session.profiles[b.author]).name,
                  ),
            );
        return SafeArea(
          child: ConstrainedBox(
            constraints: BoxConstraints(
              maxHeight: MediaQuery.sizeOf(context).height * 0.6,
            ),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
                  child: Text(
                    l.moderate,
                    style: Theme.of(context).textTheme.titleMedium,
                  ),
                ),
                if (targets.isEmpty)
                  Padding(
                    padding: const EdgeInsets.fromLTRB(16, 0, 16, 16),
                    child: Text(
                      l.callNoModerationTargets,
                      style: Theme.of(context).textTheme.bodySmall,
                    ),
                  )
                else
                  Flexible(
                    child: ListView(
                      shrinkWrap: true,
                      children: [
                        for (final participant in targets)
                          _targetTile(context, l, participant),
                      ],
                    ),
                  ),
              ],
            ),
          ),
        );
      },
    );
  }

  Widget _targetTile(
    BuildContext context,
    AppLocalizations l,
    CallParticipant participant,
  ) {
    final profile = session.profiles[participant.author];
    final name = authorLabel(participant.author, profile);
    final verbs = session.verbsFor(participant.author);
    final actions = callModerationActions(session, participant.author);
    final muted = verbs.contains('mute');
    final deafened = verbs.contains('deafen');
    return ListTile(
      key: Key('call-mod-${participant.author}'),
      leading: UserAvatar(
        pubkey: participant.author,
        profile: profile,
        radius: 16,
      ),
      title: Text(
        name.name,
        style: TextStyle(
          fontStyle: participant.otherTransport
              ? FontStyle.italic
              : FontStyle.normal,
          fontWeight: name.placeholder ? FontWeight.normal : FontWeight.bold,
        ),
      ),
      subtitle: participant.otherTransport
          ? Text(
              l.callElsewhere(
                participant.transport.isEmpty ? '?' : participant.transport,
              ),
              style: Theme.of(context).textTheme.bodySmall,
            )
          : null,
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          // CORD-07 §7: the icon reflects the order already standing on the
          // member, so staff can see who is muted/deafened before acting.
          if (actions.contains('mute'))
            IconButton(
              key: Key('call-mod-mute-${participant.author}'),
              tooltip: muted ? l.unmute : l.mute,
              icon: Icon(muted ? Icons.mic_off : Icons.mic, size: 20),
              onPressed: () => unawaited(
                session.sendDirective(
                  participant.author,
                  muted ? 'unmute' : 'mute',
                ),
              ),
            ),
          if (actions.contains('deafen'))
            IconButton(
              key: Key('call-mod-deafen-${participant.author}'),
              tooltip: deafened ? l.undeafen : l.deafen,
              icon: Icon(
                deafened ? Icons.headset_off : Icons.headset,
                size: 20,
              ),
              onPressed: () => unawaited(
                session.sendDirective(
                  participant.author,
                  deafened ? 'undeafen' : 'deafen',
                ),
              ),
            ),
          if (actions.contains('disconnect'))
            IconButton(
              key: Key('call-mod-disconnect-${participant.author}'),
              tooltip: l.disconnect,
              icon: const Icon(Icons.link_off, size: 20),
              onPressed: () => unawaited(
                session.sendDirective(participant.author, 'disconnect'),
              ),
            ),
        ],
      ),
    );
  }
}

/// callAuthorForIdentity maps an SFU identity to the member pubkey the CORD-07
/// presence roster reports for it. A tile keyed by identity can then use the
/// same kind-0 profile the chat already resolved instead of the broker handle.
/// An identity no roster entry knows is returned unchanged.
@visibleForTesting
String callAuthorForIdentity(
  Map<String, CallParticipant> participants,
  String identity,
) {
  if (identity.isEmpty) return '';
  for (final participant in participants.values) {
    if (participant.identity == identity) return participant.author;
  }
  return identity;
}

/// VideoChoice is the subset of a track publication [chooseVideo] decides on.
typedef VideoChoice = ({bool muted, bool video, bool screenShare});

/// chooseVideo picks the index of the video publication to render: an unmuted
/// video publication, preferring a screen share over the camera, or null when
/// there is none. Muted publications are skipped so a camera turned off stops
/// rendering its last frame. Pure so the precedence and mute rules are testable
/// without a LiveKit room.
@visibleForTesting
int? chooseVideo(List<VideoChoice> publications) {
  int? fallback;
  for (var i = 0; i < publications.length; i++) {
    final publication = publications[i];
    if (publication.muted || !publication.video) continue;
    if (publication.screenShare) return i;
    fallback ??= i;
  }
  return fallback;
}
