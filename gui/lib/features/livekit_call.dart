import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_webrtc/flutter_webrtc.dart' as rtc;
import 'package:livekit_client/livekit_client.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/l10n/app_localizations.dart';

/// LiveKitCall owns one CORD-07 media session. It connects to the SFU with the
/// broker token, feeds CORD-07 per-identity sender keys into LiveKit's E2EE
/// key provider, and publishes microphone, camera, and screen share.
///
/// Media never flows through the Go engine: the engine only derives keys
/// (`VoiceService.SenderKey`) and presence; this class owns WebRTC.
class LiveKitCall extends ChangeNotifier {
  LiveKitCall({
    required this.api,
    required this.community,
    required this.channel,
    required this.localizations,
  });

  final ConcordApi api;
  final Community community;
  final Channel channel;

  /// localizations resolves the current [AppLocalizations] lazily so the
  /// non-widget class can render user-facing errors in the active locale.
  final AppLocalizations Function() localizations;

  Room? _room;
  BaseKeyProvider? _keyProvider;
  EventsListener<RoomEvent>? _listener;
  final Set<String> _keyed = <String>{};

  bool connecting = false;
  String? error;
  String identity = '';

  Room? get room => _room;

  /// onSfuParticipant is called when the SFU reports a remote participant: both
  /// the peers already in the room at connect and later joins. The base class
  /// ignores it; [CallSession] uses it to refresh the CORD-07 roster, whose
  /// presence fold can lag the media join (and without the roster entry a tile
  /// cannot map the broker identity to a member's name and avatar).
  void onSfuParticipant(String identity) {}

  bool get connected => _room?.connectionState == ConnectionState.connected;

  bool get microphoneEnabled =>
      _room?.localParticipant?.isMicrophoneEnabled() ?? false;

  bool get cameraEnabled =>
      _room?.localParticipant?.isCameraEnabled() ?? false;

  bool get screenShareEnabled =>
      _room?.localParticipant?.isScreenShareEnabled() ?? false;

  /// connect joins the SFU room [url] with [token]. The engine must already
  /// have announced presence for [identity].
  Future<void> connect({
    required String url,
    required String token,
    required String identity,
  }) async {
    await disconnect();
    this.identity = identity;
    connecting = true;
    error = null;
    notifyListeners();
    try {
      final provider = await _createKeyProvider();
      _keyProvider = provider;
      final room = Room(
        roomOptions: RoomOptions(encryption: E2EEOptions(keyProvider: provider)),
      );
      _room = room;
      final listener = room.createListener();
      _listener = listener;
      listener
        ..on<ParticipantConnectedEvent>((event) {
          onSfuParticipant(event.participant.identity);
          return _applyKey(event.participant.identity);
        })
        ..on<TrackSubscribedEvent>(
          (event) => _applyKey(event.participant.identity),
        )
        ..on<RoomDisconnectedEvent>((_) {
          error = localizations().disconnectedFromSfu;
          notifyListeners();
        });
      // Set our own key before subscribing to anything.
      await _applyKey(identity);
      await room.connect(url, token);
      // Adopt keys for participants already in the room.
      for (final participant in room.remoteParticipants.values) {
        onSfuParticipant(participant.identity);
        await _applyKey(participant.identity);
      }
      // Publishing is left to explicit user action: enabling the microphone
      // here would raise the OS permission dialog while the broker text field
      // may still be focused, which trips a Flutter macOS accessibility crash.
      room.addListener(notifyListeners);
    } catch (exception) {
      error = '$exception';
      await disconnect();
    } finally {
      connecting = false;
      notifyListeners();
    }
  }

  /// _createKeyProvider builds a per-participant key provider that derives
  /// frame keys with HKDF, matching CORD-07's media KDF. No key length is set:
  /// native derives 128 bits (AES-128), which is the project-wide target, so
  /// all of our clients (web / native / bot) agree. livekit_client's factory
  /// never sets keyDerivationAlgorithm, so it would fall back to PBKDF2, which
  /// does not key a sender the same way. Armada's AES-256 is out of scope.
  Future<BaseKeyProvider> _createKeyProvider() async {
    final options = rtc.KeyProviderOptions(
      sharedKey: false,
      ratchetSalt: Uint8List.fromList('LKFrameEncryptionKey'.codeUnits),
      ratchetWindowSize: 16,
      uncryptedMagicBytes: Uint8List.fromList('LK-ROCKS'.codeUnits),
      failureTolerance: -1,
      keyRingSize: 16,
      discardFrameWhenCryptorNotReady: false,
      keyDerivationAlgorithm: rtc.KeyDerivationAlgorithm.kHKDF,
    );
    final native = await rtc.frameCryptorFactory.createDefaultKeyProvider(options);
    return BaseKeyProvider(native, options);
  }

  /// _applyKey derives the CORD-07 sender key for one SFU identity and installs
  /// it into the LiveKit key provider. The media root never leaves the engine.
  Future<void> _applyKey(String participantIdentity) async {
    final provider = _keyProvider;
    if (provider == null || participantIdentity.isEmpty) return;
    if (_keyed.contains(participantIdentity)) return;
    try {
      final key = await api.senderKey(
        community: community.id,
        channel: channel.id,
        identity: participantIdentity,
      );
      await provider.setRawKey(key, participantId: participantIdentity);
      _keyed.add(participantIdentity);
      notifyListeners();
    } catch (exception) {
      error = localizations().senderKeyFailed('$exception');
      notifyListeners();
    }
  }

  Future<void> setMicrophoneEnabled(bool enabled) async {
    await _room?.localParticipant?.setMicrophoneEnabled(enabled);
    notifyListeners();
  }

  Future<void> setCameraEnabled(bool enabled) async {
    await _room?.localParticipant?.setCameraEnabled(enabled);
    notifyListeners();
  }

  /// switchCamera flips the local camera between the front and back facing
  /// positions (mobile). It is a no-op when the camera is off or has no
  /// published video track.
  Future<void> switchCamera() async {
    final publications = _room?.localParticipant?.videoTrackPublications;
    if (publications == null || publications.isEmpty) return;
    final track = publications.first.track;
    if (track is! LocalVideoTrack) return;
    final options = track.currentOptions;
    if (options is! CameraCaptureOptions) return;
    await track.setCameraPosition(options.cameraPosition.switched());
    notifyListeners();
  }

  Future<void> setScreenShareEnabled(bool enabled) async {
    await _room?.localParticipant?.setScreenShareEnabled(enabled);
    notifyListeners();
  }

  /// disconnect leaves the SFU room and releases the key provider.
  Future<void> disconnect() async {
    final room = _room;
    _room = null;
    room?.removeListener(notifyListeners);
    _listener?.dispose();
    _listener = null;
    _keyProvider = null;
    _keyed.clear();
    if (room != null) {
      try {
        await room.disconnect();
      } catch (_) {
        // Best effort: the room may already be gone.
      }
      await room.dispose();
    }
  }

  @override
  void dispose() {
    unawaited(disconnect());
    super.dispose();
  }
}
