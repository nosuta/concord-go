import 'dart:async';
import 'dart:io';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:video_player/video_player.dart';
import 'package:video_player_platform_interface/video_player_platform_interface.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/blossom_video.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/platform/video_source.dart';

import 'fake_concord_api.dart';

const String _videoUrl =
    'https://blossom.example/'
    '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.mp4';

void main() {
  late _FakeVideoPlayerPlatform videoPlatform;

  setUp(() {
    videoPlatform = _FakeVideoPlayerPlatform();
    VideoPlayerPlatform.instance = videoPlatform;
  });

  tearDown(() {
    CommunityMediaCache.api = null;
    CommunityMediaCache.clear();
  });

  Future<BytesVideoSource> fakeSource(Uint8List bytes, String mime) async {
    // A file that is never written: the fake platform ignores the data source,
    // and BytesVideoSource.dispose tolerates a missing file.
    final controller = VideoPlayerController.networkUrl(Uri.parse(_videoUrl));
    await controller.initialize();
    return BytesVideoSource(
      controller,
      File('${Directory.systemTemp.path}/concord-video-test.mp4'),
    );
  }

  Widget wrap(Widget child) => MaterialApp(
    localizationsDelegates: AppLocalizations.localizationsDelegates,
    supportedLocales: AppLocalizations.supportedLocales,
    home: Scaffold(body: child),
  );

  Future<void> pumpVideo(WidgetTester tester) async {
    CommunityMediaCache.api = FakeConcordApi()
      ..mediaByUrl[_videoUrl] = Uint8List.fromList(<int>[1, 2, 3]);
    await tester.pumpWidget(
      wrap(
        SizedBox(
          width: 300,
          child: BlossomVideoView(
            media: MediaRef(url: _videoUrl),
            mime: 'video/mp4',
            debugSourceFactory: fakeSource,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  /// openFullscreen taps the corner button: tapping the picture itself toggles
  /// playback now.
  Future<void> openFullscreen(WidgetTester tester) async {
    await tester.tap(find.byKey(const Key('video-open-fullscreen')));
    await tester.pumpAndSettle();
    expect(find.byType(BlossomVideoFullscreen), findsOneWidget);
  }

  testWidgets('hides the play toggle while playing and pauses on a tap', (
    tester,
  ) async {
    await pumpVideo(tester);
    expect(find.byKey(const Key('video-play-toggle')), findsOneWidget);
    // initialize() settles the paused state through the platform once.
    final pausesBefore = videoPlatform.pauseCount;

    // Starting playback clears the centre of the frame.
    await tester.tap(find.byKey(const Key('video-play-toggle')));
    await tester.pump();
    expect(videoPlatform.playCount, 1);
    expect(find.byKey(const Key('video-play-toggle')), findsNothing);

    // A tap on the picture pauses it and brings the toggle back.
    await tester.tap(find.byKey(const Key('video-surface')));
    await tester.pump();
    expect(videoPlatform.pauseCount, pausesBefore + 1);
    expect(find.byKey(const Key('video-play-toggle')), findsOneWidget);
  });

  group('BlossomVideoView fullscreen', () {
    testWidgets('tapping the fullscreen button opens the route', (
      tester,
    ) async {
      await pumpVideo(tester);
      expect(find.byType(BlossomVideoFullscreen), findsNothing);

      await openFullscreen(tester);

      // The shared controller is rendered exactly once: the inline player puts
      // up a black box while the route is on top.
      expect(find.byType(VideoPlayer), findsOneWidget);

      await tester.tap(find.byKey(const Key('video-fullscreen-close')));
      await tester.pumpAndSettle();

      expect(find.byType(BlossomVideoFullscreen), findsNothing);
      expect(find.byType(VideoPlayer), findsOneWidget);
    });

    testWidgets('the play toggle keeps working over the backdrop', (
      tester,
    ) async {
      await pumpVideo(tester);
      await openFullscreen(tester);

      await tester.tap(find.byKey(const Key('video-fullscreen-play-toggle')));
      await tester.pump();

      expect(videoPlatform.playCount, 1);

      // Close so the controller (and its position timer) is released with the
      // widget tree instead of outliving the test.
      await tester.tap(find.byKey(const Key('video-fullscreen-close')));
      await tester.pumpAndSettle();
    });

    testWidgets('escape closes the fullscreen player', (tester) async {
      await pumpVideo(tester);
      await openFullscreen(tester);

      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();

      expect(find.byType(BlossomVideoFullscreen), findsNothing);
    });
  });
}

/// _FakeVideoPlayerPlatform is the minimum `video_player` platform a widget can
/// initialize against: creation, the `initialized` event, and playback calls.
class _FakeVideoPlayerPlatform extends VideoPlayerPlatform {
  int _nextId = 1;
  final Map<int, StreamController<VideoEvent>> _events =
      <int, StreamController<VideoEvent>>{};

  int playCount = 0;
  int pauseCount = 0;

  @override
  Future<void> init() async {}

  @override
  Future<int?> createWithOptions(VideoCreationOptions options) async {
    final id = _nextId++;
    _events[id] = StreamController<VideoEvent>();
    // Emit asynchronously so initialize() has subscribed before the event.
    scheduleMicrotask(() {
      _events[id]?.add(
        VideoEvent(
          eventType: VideoEventType.initialized,
          duration: const Duration(seconds: 30),
          size: const Size(640, 360),
        ),
      );
    });
    return id;
  }

  @override
  Stream<VideoEvent> videoEventsFor(int playerId) => _events[playerId]!.stream;

  @override
  Future<void> dispose(int playerId) async {
    await _events.remove(playerId)?.close();
  }

  @override
  Future<void> setLooping(int playerId, bool looping) async {}

  @override
  Future<void> setVolume(int playerId, double volume) async {}

  @override
  Future<void> setPlaybackSpeed(int playerId, double speed) async {}

  @override
  Future<void> play(int playerId) async {
    playCount++;
  }

  @override
  Future<void> pause(int playerId) async {
    pauseCount++;
  }

  @override
  Future<void> seekTo(int playerId, Duration position) async {}

  @override
  Future<Duration> getPosition(int playerId) async => Duration.zero;

  // Fill the space the inline player's AspectRatio gives it, like the real
  // platform view does; a zero-sized view would make the surface untappable.
  @override
  Widget buildViewWithOptions(VideoViewOptions options) =>
      const SizedBox.expand();
}
