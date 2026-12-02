import 'dart:async';

import 'package:flutter/foundation.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/livekit_call.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/pb/event.pb.dart';

/// CallSession is the app-lifetime handle for one CORD-07 call. It extends
/// [LiveKitCall] (the SFU media session) with the CORD-07 presence roster and
/// the broker handshake that joins the call.
///
/// The app shell owns one session, not the inline [CallPanel] view. Moving the
/// session up means navigating to another channel, community, or the Inbox
/// unmounts the view but keeps the call running; the account-bar status and the
/// panel both render the same instance and leave through [leave].
class CallSession extends LiveKitCall {
  CallSession({
    required super.api,
    required super.community,
    required super.channel,
    required super.localizations,
  }) {
    _profiles.addListener(notifyListeners);
  }

  /// participants is the live CORD-07 presence roster, keyed by author.
  final Map<String, CallParticipant> participants = <String, CallParticipant>{};

  /// _profiles resolves names/avatars for [participants], retrying a miss so a
  /// later fetch by another screen can still name a participant.
  late final CallProfiles _profiles = CallProfiles(
    api: api,
    community: community,
    isActive: (author) => participants.containsKey(author),
  );

  /// profiles resolves names/avatars for [participants].
  Map<String, Profile> get profiles => _profiles.resolved;

  /// _rosterDelays spaces the roster refreshes an SFU join triggers: the
  /// presence fold can lag the media join by a relay round-trip.
  static const List<Duration> _rosterDelays = <Duration>[
    Duration(milliseconds: 500),
    Duration(seconds: 2),
    Duration(seconds: 5),
  ];

  Timer? _rosterTimer;
  bool _disposed = false;

  StreamSubscription<Presence>? _presence;
  StreamSubscription<Event>? _directives;

  /// Active CORD-07 §7 verbs per member pubkey, from the engine event stream.
  /// A directive is ephemeral, so the latest state replaces the earlier one.
  final Map<String, Set<String>> directiveVerbs = <String, Set<String>>{};

  /// Move destinations keyed by member pubkey.
  final Map<String, String> directiveMoves = <String, String>{};

  Set<String> verbsFor(String author) =>
      directiveVerbs[author] ?? const <String>{};

  /// Verbs the active account may apply to each member, from the engine.
  final Map<String, Set<String>> moderationRights = <String, Set<String>>{};

  bool canModerate(String author, String verb) =>
      moderationRights[author]?.contains(verb) ?? false;

  Future<void> _loadModerationRights(String author) async {
    const bits = <String, int>{
      'mute': 1 << 23,
      'deafen': 1 << 24,
      'move': 1 << 25,
      'disconnect': 1 << 26,
    };
    final granted = <String>{};
    for (final entry in bits.entries) {
      try {
        if (await api.canModerate(
          community: community.id,
          target: author,
          bit: entry.value,
        )) {
          granted.add(entry.key);
        }
      } catch (_) {
        // A failed affordance query leaves the action hidden.
      }
    }
    moderationRights[author] = granted;
    notifyListeners();
  }

  /// sendDirective publishes one moderation action through the engine.
  Future<void> sendDirective(String author, String verb) async {
    await api.sendDirective(
      community: community.id,
      channel: channel.id,
      target: author,
      verb: verb,
    );
  }

  /// busy is true while joining or leaving, so the UI can disable its controls.
  bool busy = false;

  /// canSpeak reports CORD-04 §8 SPEAK in this Channel. A member without it may
  /// still connect and listen, so the local microphone starts muted and the
  /// toggle is not offered.
  bool get canSpeak => channel.canInChannel(PermBits.speak);

  /// canVideo reports CORD-04 §8 VIDEO in this Channel: camera and screen share.
  bool get canVideo => channel.canInChannel(PermBits.video);

  /// setMicrophoneEnabled refuses to publish audio without SPEAK. Disabling is
  /// always allowed (a local mute directive relies on it).
  @override
  Future<void> setMicrophoneEnabled(bool enabled) async {
    if (enabled && !canSpeak) return;
    await super.setMicrophoneEnabled(enabled);
  }

  /// setCameraEnabled refuses to publish video without VIDEO.
  @override
  Future<void> setCameraEnabled(bool enabled) async {
    if (enabled && !canVideo) return;
    await super.setCameraEnabled(enabled);
  }

  /// setScreenShareEnabled refuses to publish without VIDEO.
  @override
  Future<void> setScreenShareEnabled(bool enabled) async {
    if (enabled && !canVideo) return;
    await super.setScreenShareEnabled(enabled);
  }

  /// joined is true once the engine has announced presence for this call.
  bool joined = false;

  /// joinError is a join/handshake failure, kept separate from the media
  /// [LiveKitCall.error] so a broken broker and a dropped SFU read differently.
  String? joinError;

  /// onSfuParticipant refreshes the roster when the media session reports a
  /// peer: the tile for that peer can only be named once the presence roster
  /// maps its broker identity to a member.
  @override
  void onSfuParticipant(String identity) => _scheduleRoster(0);

  /// _scheduleRoster re-reads the participant snapshot, retrying a few times
  /// while the media session still knows a peer the roster cannot map.
  void _scheduleRoster(int attempt) {
    if (_disposed || attempt >= _rosterDelays.length) return;
    _rosterTimer?.cancel();
    _rosterTimer = Timer(
      _rosterDelays[attempt],
      () => unawaited(_refreshRoster(attempt)),
    );
  }

  /// _refreshRoster merges the engine's current participants into the roster.
  /// It only adds or updates: leaving is event-driven, and a snapshot that was
  /// read slightly before a left event must not resurrect the member.
  Future<void> _refreshRoster(int attempt) async {
    List<CallParticipant> roster;
    try {
      roster = await api.callParticipants(
        community: community.id,
        channel: channel.id,
      );
    } catch (_) {
      return;
    }
    if (_disposed) return;
    var changed = false;
    for (final participant in roster) {
      final known = participants[participant.author];
      if (known != null && known.identity == participant.identity) continue;
      participants[participant.author] = participant;
      _loadModerationRights(participant.author);
      changed = true;
    }
    if (changed) notifyListeners();
    _profiles.resolve(roster.map((participant) => participant.author));
    if (_hasUnmappedPeers) _scheduleRoster(attempt + 1);
  }

  /// _hasUnmappedPeers reports whether the media session knows a peer the
  /// roster cannot map to a member yet.
  bool get _hasUnmappedPeers {
    final room = this.room;
    if (room == null) return false;
    for (final participant in room.remoteParticipants.values) {
      final identity = participant.identity;
      if (!participants.values.any((p) => p.identity == identity)) return true;
    }
    return false;
  }

  /// start subscribes to presence and joins the call. It resolves the broker
  /// from settings, fetches the SFU token, announces presence, and connects the
  /// media session with the microphone on and the camera off.
  Future<void> start() async {
    busy = true;
    joinError = null;
    notifyListeners();
    _presence?.cancel();
    _presence = api
        .presence(community: community.id, channel: channel.id)
        .listen(_onPresence, onError: (_) {});
    _directives?.cancel();
    _directives = api
        .subscribe(community: community.id)
        .listen(_onEvent, onError: (_) {});
    try {
      final broker = api.settings.broker.trim();
      if (broker.isEmpty) {
        joinError = localizations().callNeedsBroker;
        return;
      }
      // Our own presence is announced only after joining, and the roster may
      // not echo it back, so resolve our profile up front: otherwise the local
      // tile (and the moderation sheet's name) keep the key-shape placeholder.
      _profiles.resolve(<String>[api.activeAccount]);
      final roster = await api.callParticipants(
        community: community.id,
        channel: channel.id,
      );
      for (final participant in roster) {
        participants[participant.author] = participant;
      }
      _profiles.resolve(roster.map((p) => p.author));
      for (final participant in roster) {
        _loadModerationRights(participant.author);
      }

      final rendezvous = await api.rendezvous(
        community: community.id,
        channel: channel.id,
        origin: broker,
      );
      final grant = await api.brokerGrant(
        community: community.id,
        channel: channel.id,
        broker: rendezvous.target,
      );
      final token = await api.fetchBrokerToken(grant);
      if (token.identity.isEmpty) {
        throw StateError('broker response missing identity');
      }
      await api.joinCall(
        community: community.id,
        channel: channel.id,
        broker: rendezvous.target,
        identity: token.identity,
      );
      joined = true;
      notifyListeners();
      // Let our own presence (and any fold that just landed) reach the roster.
      _scheduleRoster(0);
      if (token.url.isNotEmpty && token.token.isNotEmpty) {
        await connect(
          url: token.url,
          token: token.token,
          identity: token.identity,
        );
        // Default media state: microphone on only when SPEAK is held, camera
        // off (GUI-35, CORD-04 §8).
        await setMicrophoneEnabled(canSpeak);
        await setCameraEnabled(false);
      }
    } catch (error) {
      joinError = '$error';
    } finally {
      busy = false;
      notifyListeners();
    }
  }

  /// leave disconnects the media session and announces the departure. It is a
  /// no-op while a join/leave is already in flight.
  Future<void> leave() async {
    if (busy) return;
    busy = true;
    joinError = null;
    notifyListeners();
    try {
      await disconnect();
      await api.leaveCall(community: community.id, channel: channel.id);
      joined = false;
    } catch (error) {
      joinError = '$error';
    } finally {
      busy = false;
      notifyListeners();
    }
  }

  /// _onEvent folds CORD-07 §7 directives. A directive naming this account is
  /// enforced locally: the engine already checked the moderator's authority,
  /// so the client only has to stop publishing the affected media.
  void _onEvent(Event event) {
    if (event.whichEvent() != Event_Event.directive) return;
    final directive = event.directive;
    if (directive.channel != channel.id) return;
    final target = directive.target;
    final verbs = directiveVerbs.putIfAbsent(target, () => <String>{});
    switch (directive.verb) {
      case 'mute':
        verbs.add('mute');
        break;
      case 'unmute':
        verbs.remove('mute');
        break;
      case 'deafen':
        verbs.add('deafen');
        verbs.add('mute');
        break;
      case 'undeafen':
        verbs.remove('deafen');
        break;
      case 'move':
        if (directive.to.isNotEmpty) directiveMoves[target] = directive.to;
        break;
      case 'disconnect':
        verbs.add('disconnect');
        break;
    }
    if (verbs.isEmpty) directiveVerbs.remove(target);
    notifyListeners();

    if (target != api.activeAccount) return;
    if (directive.verb == 'mute' || directive.verb == 'deafen') {
      setMicrophoneEnabled(false);
    }
    if (directive.verb == 'deafen') {
      setCameraEnabled(false);
    }
    if (directive.verb == 'disconnect' && joined) {
      leave();
    }
  }

  void _onPresence(Presence presence) {
    if (presence.joined) {
      participants[presence.author] = CallParticipant(
        author: presence.author,
        identity: presence.identity,
        broker: presence.broker,
        at: 0,
        verified: presence.verified,
        transport: presence.transport,
        endpoint: presence.endpoint,
        relay: presence.relay,
        otherTransport: presence.otherTransport,
      );
    } else {
      participants.remove(presence.author);
    }
    notifyListeners();
    if (presence.joined) {
      _profiles.resolve(<String>[presence.author]);
      _loadModerationRights(presence.author);
    }
  }

  @override
  void dispose() {
    _disposed = true;
    _rosterTimer?.cancel();
    _presence?.cancel();
    _directives?.cancel();
    _profiles.removeListener(notifyListeners);
    _profiles.dispose();
    super.dispose();
  }
}

/// CallProfiles resolves and holds the kind-0 metadata of a CORD-07 roster. The
/// inline call panel (through [CallSession]) and the pre-join call banner share
/// it, so the same name resolution rules apply before and after joining.
///
/// A lookup that found nothing is retried a bounded number of times: the engine
/// caches a miss as a zero profile, and another screen (the chat, the member
/// list) may resolve the same author moments later. Retrying upgrades the npub
/// placeholder to the real name without querying members that have no kind-0 at
/// all forever.
class CallProfiles extends ChangeNotifier {
  CallProfiles({required this.api, required this.community, this.isActive});

  final ConcordApi api;
  final Community community;

  /// isActive tells the retry whether the author still matters (still in the
  /// roster). A null check keeps every author eligible.
  final bool Function(String author)? isActive;

  /// resolved maps a member pubkey to the metadata found for it.
  final Map<String, Profile> resolved = <String, Profile>{};

  final Set<String> _requested = <String>{};
  final Map<String, int> _attempts = <String, int>{};
  final Set<Timer> _timers = <Timer>{};
  bool _disposed = false;

  /// _maxAttempts bounds the retries: a member with no kind-0 is not queried
  /// forever.
  static const int _maxAttempts = 4;

  /// _retryDelay spaces the retries; the next lookup at 10s already picks up a
  /// profile another screen resolved in between.
  static const Duration _retryDelay = Duration(seconds: 10);

  /// resolve fetches the metadata of [authors] not asked about yet. A failed
  /// request is forgotten so the next roster change retries it; a successful
  /// request that omitted an author schedules the bounded retry.
  Future<void> resolve(Iterable<String> authors) async {
    final missing = authors
        .where((author) => author.isNotEmpty && !_requested.contains(author))
        .toSet()
        .toList();
    if (missing.isEmpty) return;
    _requested.addAll(missing);
    Map<String, Profile> fetched;
    try {
      fetched = await api.profiles(community: community.id, pubkeys: missing);
    } catch (_) {
      // Profiles are advisory; allow a later retry.
      _requested.removeAll(missing);
      return;
    }
    if (_disposed) return;
    if (fetched.isNotEmpty) {
      resolved.addAll(fetched);
      notifyListeners();
    }
    for (final author in missing) {
      if (fetched.containsKey(author)) continue;
      final attempts = _attempts[author] ?? 0;
      if (attempts >= _maxAttempts) continue;
      _attempts[author] = attempts + 1;
      late final Timer timer;
      timer = Timer(_retryDelay, () {
        _timers.remove(timer);
        if (_disposed) return;
        if (!(isActive?.call(author) ?? true)) return;
        _requested.remove(author);
        resolve(<String>[author]);
      });
      _timers.add(timer);
    }
  }

  @override
  void dispose() {
    _disposed = true;
    for (final timer in _timers) {
      timer.cancel();
    }
    _timers.clear();
    super.dispose();
  }
}
