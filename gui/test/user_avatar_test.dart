import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hexpattern/hexpattern.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/user_avatar.dart';

/// A real 64-char hex pubkey, the shape hexpattern and NIP-19 require.
const String _pubkey =
    '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';

/// _PendingImage is a test image that never resolves and never errors, so a
/// "picture is set" avatar stays in its declared state without the network.
class _PendingImage extends ImageProvider<_PendingImage> {
  @override
  Future<_PendingImage> obtainKey(ImageConfiguration configuration) =>
      SynchronousFuture<_PendingImage>(this);

  @override
  ImageStreamCompleter loadImage(
    _PendingImage key,
    ImageDecoderCallback decode,
  ) => OneFrameImageStreamCompleter(Completer<ImageInfo>().future);
}

const Profile _withPicture = Profile(
  pubkey: _pubkey,
  name: 'alice',
  displayName: 'Alice',
  about: '',
  picture: 'https://example.com/alice.png',
  nip05: '',
);

const Profile _withoutPicture = Profile(
  pubkey: _pubkey,
  name: 'alice',
  displayName: 'Alice',
  about: '',
  picture: '',
  nip05: '',
);

void main() {
  setUp(resetUserAvatarFailures);

  testWidgets('shows the key-shape placeholder without a picture (GUI-52)', (
    tester,
  ) async {
    await tester.pumpWidget(
      const MaterialApp(
        home: UserAvatar(pubkey: _pubkey, profile: _withoutPicture),
      ),
    );
    await tester.pump();

    expect(find.byType(HexPattern), findsOneWidget);
    expect(find.byType(Image), findsNothing);
    final avatar = tester.widget<CircleAvatar>(find.byType(CircleAvatar));
    expect(avatar.foregroundImage, isNull);
  });

  testWidgets('hides the placeholder when a picture is set (GUI-52)', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        home: UserAvatar(
          pubkey: _pubkey,
          profile: _withPicture,
          imageOverride: _PendingImage(),
        ),
      ),
    );
    await tester.pump();

    // A transparent PNG must not reveal a placeholder behind it, so the child
    // is empty while the picture is present.
    expect(find.byType(HexPattern), findsNothing);
    final avatar = tester.widget<CircleAvatar>(find.byType(CircleAvatar));
    expect(avatar.backgroundColor, Colors.transparent);
    expect(avatar.foregroundImage, isA<_PendingImage>());
  });

  testWidgets('shows the placeholder again when the picture fails (GUI-52)', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        home: UserAvatar(
          pubkey: _pubkey,
          profile: _withPicture,
          imageOverride: _PendingImage(),
        ),
      ),
    );
    await tester.pump();

    final avatar = tester.widget<CircleAvatar>(find.byType(CircleAvatar));
    avatar.onForegroundImageError!(Exception('boom'), StackTrace.empty);
    // The error is handled in a post-frame callback, so two pumps are needed.
    await tester.pump();
    await tester.pump();

    expect(find.byType(HexPattern), findsOneWidget);
    final failed = tester.widget<CircleAvatar>(find.byType(CircleAvatar));
    expect(failed.foregroundImage, isNull);
  });

  testWidgets('shows a warning icon for a non-hex key (GUI-52)', (
    tester,
  ) async {
    await tester.pumpWidget(
      const MaterialApp(
        home: UserAvatar(pubkey: 'aaaa', profile: _withoutPicture),
      ),
    );
    await tester.pump();

    expect(find.byType(HexPattern), findsNothing);
    expect(find.byIcon(Icons.warning_amber_rounded), findsOneWidget);
  });

  testWidgets('does not re-attempt a failed picture URL on a fresh avatar '
      '(WEB_WASM_NOTES §11)', (tester) async {
    // First avatar errors its picture (via the override, so no network).
    await tester.pumpWidget(
      MaterialApp(
        home: UserAvatar(
          pubkey: _pubkey,
          profile: _withPicture,
          imageOverride: _PendingImage(),
        ),
      ),
    );
    await tester.pump();
    tester
        .widget<CircleAvatar>(find.byType(CircleAvatar))
        .onForegroundImageError!(Exception('boom'), StackTrace.empty);
    await tester.pump();
    await tester.pump();

    // A fresh avatar with the same (now-known-bad) URL must not build a
    // NetworkImage, so a scroll does not re-issue the failing fetch.
    await tester.pumpWidget(
      const MaterialApp(
        home: UserAvatar(pubkey: _pubkey, profile: _withPicture),
      ),
    );
    await tester.pump();
    final avatar = tester.widget<CircleAvatar>(find.byType(CircleAvatar));
    expect(avatar.foregroundImage, isNull);
    expect(find.byType(HexPattern), findsOneWidget);
  });

  testWidgets('paints the key shape in the theme placeholder color, inset from '
      'the edge (GUI-59)', (tester) async {
    await tester.pumpWidget(
      const MaterialApp(
        home: UserAvatar(pubkey: _pubkey, profile: _withoutPicture),
      ),
    );
    await tester.pump();

    final finder = find.byType(HexPattern);
    final pattern = tester.widget<HexPattern>(finder);
    // Role colors are never applied to the key shape (GUI-59): it always uses
    // the theme-aware placeholder color.
    final placeholder = AppTheme.placeholder(tester.element(finder));
    expect(pattern.start, placeholder);
    expect(pattern.end, placeholder);
    // The painted square is scaled to the largest one inscribed in the circle
    // (radius 16 => diameter 32 => ~22.4), so it reads smaller than the avatar.
    expect(pattern.height, closeTo(32 * 0.7, 0.001));
  });
}
