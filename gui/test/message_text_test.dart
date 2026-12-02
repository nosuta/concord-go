import 'dart:convert';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/blossom_video.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

void main() {
  group('shortenUrl (GUI-57)', () {
    test('drops the scheme and keeps the whole path and query', () {
      expect(
        shortenUrl('https://example.com/bla/hoo?bla=foo'),
        'example.com/bla/hoo?bla=foo',
      );
    });

    test('keeps a short tail as-is without an ellipsis', () {
      expect(shortenUrl('https://example.com/a'), 'example.com/a');
      expect(shortenUrl('https://example.com/bla/hoo'), 'example.com/bla/hoo');
    });

    test('drops only the fragment', () {
      expect(
        shortenUrl('https://example.com/bla/hoo?bla=foo#section-2'),
        'example.com/bla/hoo?bla=foo',
      );
      // An invite's decryption token lives in the fragment, so the label keeps
      // the rest of the link readable.
      expect(
        shortenUrl('https://example.com/invite/naddr1qqqq#tok'),
        'example.com/invite/naddr1qqqq',
      );
    });

    test('handles a bare host and a trailing slash', () {
      expect(shortenUrl('https://example.com'), 'example.com');
      expect(shortenUrl('https://example.com/'), 'example.com');
    });

    test('keeps the port', () {
      expect(shortenUrl('http://localhost:8080/x'), 'localhost:8080/x');
    });

    test('returns non-http URLs unchanged', () {
      expect(shortenUrl('mailto:a@b.com'), 'mailto:a@b.com');
      expect(shortenUrl('naddr1qqqq'), 'naddr1qqqq');
    });
  });

  group('MessageBody (GUI-57)', () {
    Widget wrap(Widget child) => MaterialApp(home: Scaffold(body: child));

    Iterable<TextSpan> allSpans(InlineSpan span) sync* {
      if (span is TextSpan) {
        yield span;
        for (final child in span.children ?? const <InlineSpan>[]) {
          yield* allSpans(child);
        }
      }
    }

    testWidgets('highlights a resolved CORD-04 role ping', (tester) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: 'hi @Moderators please',
            roleMentions: <RoleMention>[
              RoleMention(roleId: 'r', name: 'Moderators', color: 0x00FF00),
            ],
          ),
        ),
      );
      final rich = tester.widget<RichText>(find.byType(RichText).first);
      final ping = allSpans(
        rich.text,
      ).firstWhere((span) => span.text == '@Moderators');
      expect(ping.style?.color, const Color(0xFF00FF00));
    });

    testWidgets('renders plain text untouched when there is no URL', (
      tester,
    ) async {
      await tester.pumpWidget(wrap(const MessageBody(content: 'hello world')));
      expect(find.text('hello world'), findsOneWidget);
    });

    testWidgets('renders the shortened URL and taps the original', (
      tester,
    ) async {
      Uri? opened;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'see https://example.com/bla/hoo?bla=foo now',
            onOpenUrl: (uri) async => opened = uri,
          ),
        ),
      );

      expect(find.text('see example.com/bla/hoo?bla=foo now'), findsOneWidget);

      await tester.tap(find.text('see example.com/bla/hoo?bla=foo now'));
      await tester.pump();
      expect(opened, Uri.parse('https://example.com/bla/hoo?bla=foo'));
    });

    testWidgets('trims sentence punctuation from the link', (tester) async {
      Uri? opened;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'go to https://example.com/x.',
            onOpenUrl: (uri) async => opened = uri,
          ),
        ),
      );

      await tester.tap(find.text('go to example.com/x.'));
      await tester.pump();
      expect(opened, Uri.parse('https://example.com/x'));
    });
  });

  group('MessageBody custom emoji (NIP-30)', () {
    Widget wrap(Widget child) => MaterialApp(home: Scaffold(body: child));

    testWidgets('renders a defined shortcode as an inline image', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: 'hello :party: world',
            emojis: {'party': 'https://example.com/party.png'},
          ),
        ),
      );

      expect(find.byType(CustomEmojiImage), findsOneWidget);
      final image = tester.widget<Image>(find.byType(Image));
      expect(
        (image.image as NetworkImage).url,
        'https://example.com/party.png',
      );
      expect(find.text('hello :party: world'), findsNothing);
    });

    testWidgets('keeps an undefined shortcode as literal text', (tester) async {
      await tester.pumpWidget(
        wrap(const MessageBody(content: 'hello :party:')),
      );

      expect(find.byType(CustomEmojiImage), findsNothing);
      expect(find.text('hello :party:'), findsOneWidget);
    });

    testWidgets('substitutes every occurrence', (tester) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: ':party: and :party:',
            emojis: {'party': 'https://example.com/party.png'},
          ),
        ),
      );

      expect(find.byType(CustomEmojiImage), findsNWidgets(2));
    });

    testWidgets('draws emoji jumbo when the body is only custom emoji', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: 'hello :party: world',
            emojis: {'party': 'https://example.com/party.png'},
          ),
        ),
      );
      final inline = tester
          .widget<CustomEmojiImage>(find.byType(CustomEmojiImage))
          .size;

      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: ' :party: :party: ',
            emojis: {'party': 'https://example.com/party.png'},
          ),
        ),
      );
      final jumbo = tester
          .widget<CustomEmojiImage>(find.byType(CustomEmojiImage).first)
          .size;
      expect(jumbo, closeTo(inline * 2, 0.001));
    });
  });

  group('isCustomEmojiOnly (NIP-30)', () {
    const emojis = {'party': 'https://example.com/party.png'};

    test('true only for whitespace plus defined shortcodes', () {
      expect(isCustomEmojiOnly(':party:', emojis), isTrue);
      expect(isCustomEmojiOnly('  :party:\n:party: ', emojis), isTrue);
    });

    test('false when mixed with text, undefined, or empty', () {
      expect(isCustomEmojiOnly('hi :party:', emojis), isFalse);
      expect(isCustomEmojiOnly(':party: hi', emojis), isFalse);
      expect(isCustomEmojiOnly(':unknown:', emojis), isFalse);
      expect(isCustomEmojiOnly(':party:', const {}), isFalse);
      expect(isCustomEmojiOnly('', emojis), isFalse);
      expect(isCustomEmojiOnly('   ', emojis), isFalse);
    });
  });

  group('MessageBody inline Blossom images (BLOSSOM_TODO Phase 1)', () {
    Widget wrap(Widget child) => MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(body: child),
    );

    const sha =
        '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';
    final imageUrl = 'https://blossom.example/$sha.png';
    // A 1x1 transparent PNG, enough for Image.memory to decode.
    final png = Uint8List.fromList(
      base64Decode(
        'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+M9QDwADhgGA'
        'WjR9awAAAABJRU5ErkJggg==',
      ),
    );

    FakeConcordApi api() => CommunityMediaCache.api! as FakeConcordApi;

    setUp(() {
      CommunityMediaCache.clear();
      CommunityMediaCache.api = FakeConcordApi();
    });
    tearDown(() {
      CommunityMediaCache.api = null;
      CommunityMediaCache.clear();
    });

    testWidgets('renders an image and hides the raw URL once loaded', (
      tester,
    ) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl now')));
      await tester.pumpAndSettle();

      expect(find.byType(BlossomImageView), findsOneWidget);
      expect(find.byType(Image), findsOneWidget);
      // The raw link is hidden only after the bytes render.
      expect(find.textContaining('blossom.example'), findsNothing);
    });

    testWidgets('hides the raw URL as soon as the media block is shown', (
      tester,
    ) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl now')));
      // The first frame still waits for the bytes, but the inline block already
      // represents the URL, so the shortened link must not be shown beside it.
      expect(find.byType(BlossomImageView), findsOneWidget);
      expect(find.textContaining('blossom.example'), findsNothing);

      await tester.pumpAndSettle();
      expect(find.textContaining('blossom.example'), findsNothing);
    });

    testWidgets('sizes the loading placeholder from the attachment dim', (
      tester,
    ) async {
      const url =
          'https://blossom.example/'
          'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png';
      await tester.pumpWidget(
        wrap(
          const SizedBox(
            width: 300,
            child: MessageBody(
              content: '',
              attachments: <MediaAttachment>[
                MediaAttachment(url: url, mime: 'image/png', dim: '1000x500'),
              ],
            ),
          ),
        ),
      );
      // The placeholder already reserves the display size (width-limited,
      // height-capped), so the timeline does not jump when the bytes arrive.
      final placeholder = find.descendant(
        of: find.byType(BlossomImageView),
        matching: find.byType(Container),
      );
      expect(tester.getSize(placeholder), const Size(300, 150));
    });

    testWidgets('reserves a fixed footprint when dim is unknown', (
      tester,
    ) async {
      const url =
          'https://blossom.example/'
          'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png';
      await tester.pumpWidget(
        wrap(
          const SizedBox(
            width: 300,
            child: MessageBody(
              content: '',
              attachments: <MediaAttachment>[
                MediaAttachment(url: url, mime: 'image/png'),
              ],
            ),
          ),
        ),
      );
      // No NIP-92 dim: the placeholder still has a stable size, so a later
      // image load cannot change the row's extent.
      final placeholder = find.descendant(
        of: find.byType(BlossomImageView),
        matching: find.byType(Container),
      );
      expect(tester.getSize(placeholder), const Size(300, 200));
    });

    testWidgets('sizes the video placeholder from the attachment dim', (
      tester,
    ) async {
      const url =
          'https://blossom.example/'
          'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.mp4';
      await tester.pumpWidget(
        wrap(
          const SizedBox(
            width: 300,
            child: MessageBody(
              content: '',
              attachments: <MediaAttachment>[
                MediaAttachment(url: url, mime: 'video/mp4', dim: '640x360'),
              ],
            ),
          ),
        ),
      );
      final aspect = tester.widget<AspectRatio>(
        find.descendant(
          of: find.byType(BlossomVideoView),
          matching: find.byType(AspectRatio),
        ),
      );
      expect(aspect.aspectRatio, closeTo(640 / 360, 0.0001));
    });

    testWidgets('keeps the link when the image cannot be fetched', (
      tester,
    ) async {
      // No mediaByUrl entry: the fetch resolves to null.
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl now')));
      await tester.pumpAndSettle();

      expect(find.byType(BlossomImageView), findsOneWidget);
      expect(find.textContaining('blossom.example'), findsOneWidget);
    });

    testWidgets('keeps non-media URLs as links', (tester) async {
      await tester.pumpWidget(
        wrap(const MessageBody(content: 'see https://example.com/page now')),
      );

      expect(find.byType(BlossomImageView), findsNothing);
      expect(find.textContaining('example.com/page'), findsOneWidget);
    });

    testWidgets('does not render media in a capped preview', (tester) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(
        wrap(MessageBody(content: imageUrl, maxLines: 1)),
      );
      await tester.pumpAndSettle();

      expect(find.byType(BlossomImageView), findsNothing);
      // The capped preview keeps the link so the reader can still reach it.
      expect(find.textContaining('blossom.example'), findsOneWidget);
    });

    testWidgets('renders an encrypted imeta attachment via the engine', (
      tester,
    ) async {
      const url =
          'https://blossom.example/'
          'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.jpeg';
      api().mediaByUrl[url] = png;
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: '',
            attachments: <MediaAttachment>[
              MediaAttachment(
                url: url,
                mime: 'image/jpeg',
                key:
                    '1111111111111111111111111111111111111111111111111111111111111111',
                nonce: '22222222222222222222222222222222',
                hash:
                    '3333333333333333333333333333333333333333333333333333333333333333',
              ),
            ],
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(BlossomImageView), findsOneWidget);
      expect(find.byType(Image), findsOneWidget);
      // The decryption parameters reach the engine; the ciphertext never does.
      final pointer = api().mediaPointers.single;
      expect(pointer.key, isNotEmpty);
      expect(pointer.nonce, isNotEmpty);
      expect(pointer.hash, isNotEmpty);
    });

    testWidgets('renders a video attachment as a player', (tester) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: '',
            attachments: <MediaAttachment>[
              MediaAttachment(
                url: 'https://blossom.example/$sha.mp4',
                mime: 'video/mp4',
              ),
            ],
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(BlossomVideoView), findsOneWidget);
      expect(find.byType(BlossomImageView), findsNothing);
    });

    testWidgets('renders a content video URL as a player', (tester) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(content: 'watch https://blossom.example/$sha.mp4 now'),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(BlossomVideoView), findsOneWidget);
    });

    testWidgets('marks an unplayable container unavailable', (tester) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: '',
            attachments: <MediaAttachment>[
              MediaAttachment(url: 'https://blossom.example/$sha.avi'),
            ],
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('Media unavailable'), findsOneWidget);
    });

    testWidgets('ignores audio attachments for now', (tester) async {
      await tester.pumpWidget(
        wrap(
          const MessageBody(
            content: '',
            attachments: <MediaAttachment>[
              MediaAttachment(url: 'https://blossom.example/$sha.mp3'),
            ],
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(BlossomImageView), findsNothing);
      expect(find.byType(BlossomVideoView), findsNothing);
    });

    testWidgets('renders a URL that is also an attachment only once, with its '
        'decryption params', (tester) async {
      final url = 'https://blossom.example/$sha.mp4';
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'see $url',
            attachments: const <MediaAttachment>[
              MediaAttachment(
                url:
                    'https://blossom.example/'
                    '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.mp4',
                mime: 'video/mp4',
                key: 'aa',
                nonce: 'bb',
                hash: 'cc',
              ),
            ],
          ),
        ),
      );
      await tester.pumpAndSettle();

      // One block, not two (body copy skipped in favour of the attachment).
      expect(find.byType(BlossomVideoView), findsOneWidget);
      // And the engine received the key/nonce, not a bare URL.
      expect(api().mediaPointers, hasLength(1));
      expect(api().mediaPointers.single.key, 'aa');
      expect(api().mediaPointers.single.nonce, 'bb');
    });

    testWidgets('hides the body URL once its image attachment loads', (
      tester,
    ) async {
      final url = 'https://blossom.example/$sha.png';
      api().mediaByUrl[url] = png;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'see $url',
            attachments: const <MediaAttachment>[
              MediaAttachment(
                url:
                    'https://blossom.example/'
                    '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.png',
                mime: 'image/png',
              ),
            ],
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(BlossomImageView), findsOneWidget);
      expect(find.textContaining('blossom.example'), findsNothing);
    });

    testWidgets('opens an in-app lightbox when tapped', (tester) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl')));
      await tester.pumpAndSettle();

      // Invoke the tile's tap directly: the decoded 1x1 test image is too small
      // for a coordinate tap to land on reliably.
      final detector = tester.widget<GestureDetector>(
        find.descendant(
          of: find.byType(BlossomImageView),
          matching: find.byType(GestureDetector),
        ),
      );
      detector.onTap!();
      await tester.pumpAndSettle();

      expect(find.byType(BlossomLightbox), findsOneWidget);
      expect(find.byKey(const Key('media-lightbox-close')), findsOneWidget);

      await tester.tap(find.byKey(const Key('media-lightbox-close')));
      await tester.pumpAndSettle();
      expect(find.byType(BlossomLightbox), findsNothing);
    });

    testWidgets('closes the lightbox with the Escape key', (tester) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl')));
      await tester.pumpAndSettle();

      tester
          .widget<GestureDetector>(
            find.descendant(
              of: find.byType(BlossomImageView),
              matching: find.byType(GestureDetector),
            ),
          )
          .onTap!();
      await tester.pumpAndSettle();
      expect(find.byType(BlossomLightbox), findsOneWidget);

      // The viewer is a fullscreen page route, which Flutter does not dismiss
      // on Escape, so the lightbox binds the key itself.
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();

      expect(find.byType(BlossomLightbox), findsNothing);
      // The message is still there: only the viewer was popped.
      expect(find.byType(MessageBody), findsOneWidget);
    });

    testWidgets('double-tap zooms the lightbox to a clamped cover fill', (
      tester,
    ) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl')));
      await tester.pumpAndSettle();

      final detector = tester.widget<GestureDetector>(
        find.descendant(
          of: find.byType(BlossomImageView),
          matching: find.byType(GestureDetector),
        ),
      );
      detector.onTap!();
      await tester.pumpAndSettle();

      // The viewer starts fitted (contain) and not zoomed.
      expect(find.byKey(const Key('media-lightbox-fit')), findsOneWidget);
      expect(find.byKey(const Key('media-lightbox-zoom')), findsNothing);

      // Double-tap 50px above the centre, away from the close button.
      final center = tester.getCenter(find.byType(BlossomLightbox));
      Future<void> doubleTapAt(Offset position) async {
        await tester.tapAt(position);
        await tester.pump(const Duration(milliseconds: 50));
        await tester.tapAt(position);
        await tester.pumpAndSettle();
      }

      await doubleTapAt(center - const Offset(0, 50));

      // A 1x1 image in the 800x600 test viewport: the fitted size is 600x600,
      // so the cover scale is 4/3 and the scaled image is 800x800 — vertical
      // overflow only.
      expect(find.byKey(const Key('media-lightbox-zoom')), findsOneWidget);
      final zoomed = tester.widget<Transform>(
        find.byKey(const Key('media-lightbox-zoom')),
      );
      expect(zoomed.transform.getMaxScaleOnAxis(), closeTo(4 / 3, 0.001));

      // The tapped point (50px above centre) is moved under the centre: a
      // 66.7px pan, within the 100px edge clamp.
      expect(zoomed.transform.getTranslation().y, closeTo(200 / 3, 0.001));
      expect(zoomed.transform.getTranslation().x, closeTo(0, 0.001));

      // Dragging past the overflow clamps at the image's edge (100px), so the
      // backdrop can never be revealed.
      await tester.dragFrom(center, const Offset(0, 400));
      await tester.pumpAndSettle();
      final panned = tester.widget<Transform>(
        find.byKey(const Key('media-lightbox-zoom')),
      );
      expect(panned.transform.getTranslation().y, closeTo(100, 0.001));
      expect(panned.transform.getTranslation().x, closeTo(0, 0.001));

      // A second double-tap restores the fitted view.
      await doubleTapAt(center);
      expect(find.byKey(const Key('media-lightbox-fit')), findsOneWidget);
      expect(find.byKey(const Key('media-lightbox-zoom')), findsNothing);
    });

    testWidgets('lightbox pan keeps its momentum after the finger lifts', (
      tester,
    ) async {
      api().mediaByUrl[imageUrl] = png;
      await tester.pumpWidget(wrap(MessageBody(content: 'look $imageUrl')));
      await tester.pumpAndSettle();
      tester
          .widget<GestureDetector>(
            find.descendant(
              of: find.byType(BlossomImageView),
              matching: find.byType(GestureDetector),
            ),
          )
          .onTap!();
      await tester.pumpAndSettle();

      final center = tester.getCenter(find.byType(BlossomLightbox));
      await tester.tapAt(center);
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tapAt(center);
      await tester.pumpAndSettle();

      double translationY() => tester
          .widget<Transform>(find.byKey(const Key('media-lightbox-zoom')))
          .transform
          .getTranslation()
          .y;

      // A short downward flick: the finger covers only a few dozen pixels, so
      // anything beyond that comes from the momentum.
      await tester.flingFrom(center, const Offset(0, 30), 1200);
      final afterDrag = translationY();
      await tester.pump(const Duration(milliseconds: 100));
      final afterFling = translationY();
      expect(afterFling, greaterThan(afterDrag));

      // It coasts until the image's edge and stops there (the 100px clamp).
      await tester.pumpAndSettle();
      expect(translationY(), closeTo(100, 0.001));
    });
  });

  group('messageReferences (GUI-58)', () {
    test('detects an invite link whole, with its fragment token', () {
      const ref =
          'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'
          '#abc123';
      expect(messageReferences('join $ref now'), <String>[ref]);
    });

    test('stops an invite fragment at Japanese prose or punctuation', () {
      const ref =
          'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'
          '#AQB-abc_123';
      // A fragment is base64url; prose directly after it (common in Japanese,
      // where no space is used) must not become part of the secret.
      expect(messageReferences('$ref」'), <String>[ref]);
      expect(messageReferences('「$ref」。'), <String>[ref]);
      expect(messageReferences('$refです'), <String>[ref]);
    });

    test('detects a legacy link whose base kept empty query markers', () {
      const broken =
          'http://localhost:9999/?#/invite/'
          'naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#AQB-abc_123';
      // The whole raw token is reported; the Go resolver uses the last '#'
      // and the last /invite/ to recover the locator and token.
      expect(messageReferences(broken), <String>[broken]);
    });

    test('detects a bare naddr, with or without a fragment', () {
      expect(
        messageReferences('see naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'),
        <String>['naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'],
      );
      expect(
        messageReferences('see naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#frag'),
        <String>['naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#frag'],
      );
    });

    test('extracts a naddr from a web URL', () {
      expect(
        messageReferences(
          'pack https://njump.me/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn/x',
        ),
        <String>['naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'],
      );
    });

    test('reads a naddr after nostr:', () {
      expect(
        messageReferences('pack nostr:naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'),
        <String>['naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn'],
      );
    });

    test('does not double count the naddr inside an invite URL', () {
      final refs = messageReferences(
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#f',
      );
      expect(refs, hasLength(1));
    });

    test('dedupes references and ignores plain URLs', () {
      expect(
        messageReferences(
          'https://example.com/x '
          'naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn '
          'naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn',
        ),
        hasLength(1),
      );
    });
  });

  group('reference cards (GUI-58)', () {
    const communityHex =
        '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';
    const inviteRef =
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#tok';
    const invitePreview = ReferencePreview(
      kind: ReferenceKind.invite,
      title: 'Vector Community',
      subtitle: '',
      author: '',
      eventKind: 0,
      community: communityHex,
      icon: null,
      expiresAt: 0,
      channelCount: 3,
    );

    setUp(ReferencePreviewCache.clear);
    tearDown(ReferencePreviewCache.clear);

    Widget wrap(Widget child) => MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(body: child),
    );

    testWidgets('renders an invite card when the reference resolves', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async {
              expect(ref, inviteRef);
              return invitePreview;
            },
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('Vector Community'), findsOneWidget);
      expect(find.text('3 channels'), findsOneWidget);
      expect(find.byType(ReferenceCardView), findsOneWidget);
    });

    testWidgets('hides the raw link once its card is shown', (tester) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async => invitePreview,
          ),
        ),
      );
      await tester.pumpAndSettle();

      // The link must not appear alongside the card (GUI-58 feedback).
      expect(find.textContaining('app.example'), findsNothing);
      expect(find.byType(ReferenceCardView), findsOneWidget);
    });

    testWidgets('renders an emoji pack preview and toggles its star', (
      tester,
    ) async {
      final api = FakeConcordApi();
      const packRef = 'naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn';
      const packAddress =
          '30030:79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798:cats';
      const packPreview = ReferencePreview(
        kind: ReferenceKind.emojiSet,
        title: 'Cats',
        subtitle: '',
        author:
            '79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798',
        eventKind: 30030,
        community: '',
        icon: null,
        expiresAt: 0,
        channelCount: 0,
        emojis: <String, String>{
          'cat': 'https://example.com/cat.png',
          'kitten': 'https://example.com/kitten.png',
        },
        emojiSetAddress: packAddress,
        naddr: packRef,
      );
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'pack https://njump.me/$packRef',
            api: api,
            onResolveReference: (ref) async {
              expect(ref, packRef);
              return packPreview;
            },
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('reference-card-emoji-set')), findsOneWidget);
      expect(find.text('Cats'), findsOneWidget);
      expect(find.byIcon(Icons.star_border), findsOneWidget);
      // The star sits at the card's top-right, after the title.
      expect(
        tester.getTopLeft(find.byKey(const Key('emoji-pack-star'))).dx,
        greaterThan(tester.getTopLeft(find.text('Cats')).dx),
      );
      // The web URL is replaced by the card, not shown beside it.
      expect(find.textContaining('njump.me'), findsNothing);

      await tester.tap(find.byKey(const Key('emoji-pack-star')));
      await tester.pumpAndSettle();
      expect(api.emojiPackFavoriteCalls, hasLength(1));
      expect(api.emojiPackFavoriteCalls.single.favorite, isTrue);
      expect(find.byIcon(Icons.star), findsOneWidget);

      await tester.tap(find.byKey(const Key('emoji-pack-star')));
      await tester.pumpAndSettle();
      expect(api.emojiPackFavoriteCalls.last.favorite, isFalse);
      expect(find.byIcon(Icons.star_border), findsOneWidget);
    });

    testWidgets('keeps the link when the reference does not resolve', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async => null,
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(ReferenceCardView), findsNothing);
      expect(find.textContaining('app.example'), findsOneWidget);
    });

    testWidgets(
      're-shows a cached card instantly when it comes back into view',
      (tester) async {
        Future<ReferencePreview?> resolver(String ref) async => invitePreview;
        await tester.pumpWidget(
          wrap(
            MessageBody(
              content: 'join $inviteRef',
              onResolveReference: resolver,
            ),
          ),
        );
        await tester.pumpAndSettle();
        expect(find.byType(ReferenceCardView), findsOneWidget);

        // Simulate the row scrolling out of view (disposed) and back.
        await tester.pumpWidget(wrap(const SizedBox()));
        await tester.pumpWidget(
          wrap(
            MessageBody(
              content: 'join $inviteRef',
              onResolveReference: resolver,
            ),
          ),
        );
        // A single frame must already show the card, with no link flash.
        await tester.pump();
        expect(find.byType(ReferenceCardView), findsOneWidget);
        expect(find.textContaining('app.example'), findsNothing);
      },
    );

    testWidgets('joins the community from an invite card after confirmation', (
      tester,
    ) async {
      String? joined;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async => invitePreview,
            onJoinInvite: (link) async => joined = link,
          ),
        ),
      );
      await tester.pumpAndSettle();

      await tester.tap(find.byKey(const Key('reference-card-action')));
      await tester.pumpAndSettle();
      expect(find.text('Join this community?'), findsOneWidget);

      await tester.tap(
        find.descendant(
          of: find.byType(AlertDialog),
          matching: find.widgetWithText(FilledButton, 'Join'),
        ),
      );
      await tester.pumpAndSettle();
      expect(joined, inviteRef);
    });

    testWidgets('cancelling the join dialog does not join', (tester) async {
      var joined = false;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async => invitePreview,
            onJoinInvite: (link) async => joined = true,
          ),
        ),
      );
      await tester.pumpAndSettle();

      await tester.tap(find.byKey(const Key('reference-card-action')));
      await tester.pumpAndSettle();
      await tester.tap(find.widgetWithText(TextButton, 'Cancel'));
      await tester.pumpAndSettle();
      expect(joined, isFalse);
    });

    testWidgets('shows Open for an already-joined community and jumps to it', (
      tester,
    ) async {
      String? opened;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async => invitePreview,
            onJoinInvite: (link) async {},
            isMember: (id) => id == communityHex,
            onOpenCommunity: (id) async => opened = id,
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.widgetWithText(FilledButton, 'Open'), findsOneWidget);
      expect(find.widgetWithText(FilledButton, 'Join'), findsNothing);

      await tester.tap(find.byKey(const Key('reference-card-action')));
      await tester.pumpAndSettle();
      expect(opened, communityHex);
    });

    testWidgets('shows the profile fallback name for a bare naddr', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          const ReferenceCardView(
            preview: ReferencePreview(
              kind: ReferenceKind.profile,
              title: '',
              subtitle: 'about me',
              author:
                  '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d',
              eventKind: 0,
              community: '',
              icon: null,
              expiresAt: 0,
              channelCount: 0,
            ),
          ),
        ),
      );

      expect(find.text('80cvv07'), findsOneWidget);
      expect(find.text('about me'), findsOneWidget);
    });

    test('caches a resolved preview across lookups', () async {
      var calls = 0;
      Future<ReferencePreview?> resolver(String ref) async {
        calls++;
        return invitePreview;
      }

      await ReferencePreviewCache.resolve(inviteRef, resolver);
      await ReferencePreviewCache.resolve(inviteRef, resolver);
      expect(calls, 1);
    });

    test('invalidates a cached preview by author', () async {
      const author =
          '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
      const preview = ReferencePreview(
        kind: ReferenceKind.profile,
        title: '',
        subtitle: 'about me',
        author: author,
        eventKind: 0,
        community: '',
        icon: null,
        expiresAt: 0,
        channelCount: 0,
      );
      await ReferencePreviewCache.resolve(inviteRef, (_) async => preview);
      expect(ReferencePreviewCache.peek(inviteRef), isNotNull);

      expect(ReferencePreviewCache.invalidate(<String>[author]), isTrue);
      expect(ReferencePreviewCache.peek(inviteRef), isNull);
      // An unrelated author leaves the cache untouched.
      expect(ReferencePreviewCache.invalidate(<String>['ff']), isFalse);
    });

    testWidgets('re-resolves a reference card after a profile refresh', (
      tester,
    ) async {
      const author =
          '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
      var subtitle = 'old bio';
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'join $inviteRef',
            onResolveReference: (ref) async => ReferencePreview(
              kind: ReferenceKind.profile,
              title: '',
              subtitle: subtitle,
              author: author,
              eventKind: 0,
              community: '',
              icon: null,
              expiresAt: 0,
              channelCount: 0,
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('old bio'), findsOneWidget);

      // The engine refreshed this profile in the background; the cache is
      // invalidated and the mounted card re-resolves the new metadata.
      subtitle = 'new bio';
      expect(ReferencePreviewCache.invalidate(<String>[author]), isTrue);
      await tester.pumpAndSettle();
      expect(find.text('new bio'), findsOneWidget);
      expect(find.text('old bio'), findsNothing);
    });
  });

  group('NIP-27 mentions', () {
    const hex =
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
    const npub =
        'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6';
    const nprofile =
        'nprofile1qqsrhuxx8l9ex335q7he0f09aej04zpazpl0ne2cgukyawd24mayt8'
        'gpzdmhxue69uhhyetvv9ujuetcv9khqmr9uysqhp';

    setUp(MentionLabelCache.clear);
    tearDown(MentionLabelCache.clear);

    Widget wrap(Widget child) => MaterialApp(home: Scaffold(body: child));

    test('decodes an npub and an nprofile to the same pubkey', () {
      expect(decodeNip19Pubkey(npub), hex);
      expect(decodeNip19Pubkey(nprofile), hex);
    });

    test('rejects a bad checksum and a non-profile code', () {
      // Last character of the checksum changed: bech32 verification fails.
      expect(
        decodeNip19Pubkey(
          'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w7',
        ),
        isNull,
      );
      // A valid bech32 code, but an nsec is not a profile reference.
      expect(
        decodeNip19Pubkey(
          'nsec1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqsmhltgl',
        ),
        isNull,
      );
    });

    testWidgets('renders @name when the profile resolves', (tester) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'hi nostr:$npub',
            onResolveMention: (pubkey) async {
              expect(pubkey, hex);
              return 'Alice';
            },
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('hi @Alice'), findsOneWidget);
      // The raw NIP-27 code is replaced, not left alongside.
      expect(find.textContaining('nostr:'), findsNothing);
      expect(find.textContaining('npub1'), findsNothing);
    });

    testWidgets('re-resolves a mention label after a profile refresh', (
      tester,
    ) async {
      var name = 'Alice';
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'hi nostr:$npub',
            onResolveMention: (pubkey) async => name,
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.text('hi @Alice'), findsOneWidget);

      // The engine refreshed this profile in the background; the label cache is
      // invalidated and the mounted body re-resolves the new name.
      name = 'Alicia';
      expect(MentionLabelCache.invalidate(<String>[hex]), isTrue);
      await tester.pumpAndSettle();
      expect(find.text('hi @Alicia'), findsOneWidget);
      expect(find.text('hi @Alice'), findsNothing);
    });

    testWidgets('opens the mentioned profile when the mention is tapped', (
      tester,
    ) async {
      String? opened;
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'nostr:$npub',
            onResolveMention: (pubkey) async => 'Alice',
            onOpenMention: (pubkey) => opened = pubkey,
          ),
        ),
      );
      await tester.pumpAndSettle();

      await tester.tap(find.text('@Alice'));
      await tester.pump();
      expect(opened, hex);
    });

    testWidgets('leaves a mention untappable without onOpenMention', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'nostr:$npub',
            onResolveMention: (pubkey) async => 'Alice',
          ),
        ),
      );
      await tester.pumpAndSettle();

      // No gesture recognizer is attached, so the text is inert.
      await tester.tap(find.text('@Alice'));
      await tester.pump();
      expect(find.text('@Alice'), findsOneWidget);
    });

    testWidgets('renders an nprofile mention too', (tester) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'hi nostr:$nprofile',
            onResolveMention: (pubkey) async => 'Alice',
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('hi @Alice'), findsOneWidget);
    });

    testWidgets("renders Vector's @npub shorthand", (tester) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'hi @$npub',
            onResolveMention: (pubkey) async {
              expect(pubkey, hex);
              return 'Alice';
            },
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('hi @Alice'), findsOneWidget);
      // The raw shorthand is replaced, not left alongside.
      expect(find.textContaining('@npub1'), findsNothing);
    });

    testWidgets("falls back for Vector's @npub shorthand", (tester) async {
      await tester.pumpWidget(wrap(MessageBody(content: 'hi @$npub')));

      expect(find.text('hi @80cvv07'), findsOneWidget);
    });

    testWidgets('styles an @npub mention with onSurfaceVariant', (
      tester,
    ) async {
      await tester.pumpWidget(wrap(MessageBody(content: 'hi @$npub')));
      await tester.pumpAndSettle();

      final expected = Theme.of(
        tester.element(find.byType(MessageBody)),
      ).colorScheme.onSurfaceVariant;
      Iterable<TextSpan> allSpans(InlineSpan span) sync* {
        if (span is TextSpan) {
          yield span;
          for (final child in span.children ?? const <InlineSpan>[]) {
            yield* allSpans(child);
          }
        }
      }

      final rich = tester
          .widgetList<RichText>(find.byType(RichText))
          .firstWhere((r) => r.text.toPlainText().contains('@80cvv07'));
      final mention = allSpans(
        rich.text,
      ).firstWhere((span) => span.text == '@80cvv07');
      expect(mention.style?.color, expected);
      expect(mention.style?.decoration, TextDecoration.none);
    });

    testWidgets('does not match an @npub inside an email-like token', (
      tester,
    ) async {
      await tester.pumpWidget(wrap(MessageBody(content: 'mail me@$npub')));

      expect(find.textContaining('@npub1'), findsOneWidget);
    });

    testWidgets('falls back to @<short npub> when no metadata resolves', (
      tester,
    ) async {
      await tester.pumpWidget(
        wrap(
          MessageBody(
            content: 'hi nostr:$npub',
            onResolveMention: (pubkey) async => null,
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('hi @80cvv07'), findsOneWidget);
    });

    testWidgets('shows the fallback immediately without a resolver', (
      tester,
    ) async {
      await tester.pumpWidget(wrap(MessageBody(content: 'hi nostr:$npub')));

      expect(find.text('hi @80cvv07'), findsOneWidget);
    });

    test('caches a resolved name across lookups', () async {
      var calls = 0;
      Future<String?> resolver(String pubkey) async {
        calls++;
        return 'Alice';
      }

      await MentionLabelCache.resolve(hex, resolver);
      await MentionLabelCache.resolve(hex, resolver);
      expect(calls, 1);
      expect(MentionLabelCache.peek(hex), 'Alice');
    });
  });
}
