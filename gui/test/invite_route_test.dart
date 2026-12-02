import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/invite_route.dart';

const String _naddr = 'naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn';

void main() {
  group('InviteRoute.parse', () {
    test('parses a root invite URL and keeps the fragment token', () {
      final route = InviteRoute.parse(
        Uri.parse('https://app.example/invite/$_naddr#tok'),
      );

      expect(route, isNotNull);
      expect(route!.link, 'https://app.example/invite/$_naddr#tok');
      expect(route.returnPath, '/');
    });

    test('honours a Subpath deployment', () {
      final route = InviteRoute.parse(
        Uri.parse('https://app.example/concord/invite/$_naddr#tok'),
      );

      expect(route, isNotNull);
      expect(route!.link, 'https://app.example/concord/invite/$_naddr#tok');
      expect(route.returnPath, '/concord/');
    });

    test('drops query parameters from the canonical link', () {
      final route = InviteRoute.parse(
        Uri.parse('https://app.example/invite/$_naddr?ref=x#tok'),
      );

      expect(route, isNotNull);
      expect(route!.link, 'https://app.example/invite/$_naddr#tok');
    });

    test('preserves a long real-world locator and token', () {
      const link =
          'http://localhost:9999/invite/'
          'naddr1qqqqz9thwden5te0wfjkccte9ejxjar5duh8qatzqywhwumn8ghj7ctnd9sj'
          'uan9vd6x7unpwpczu6t09ahx7um5wgpzp9d0h7k52m0lue5r0493f8dl8qnn704dehk9v5'
          'kzqgex4cfuqg9eqvzqqqyzz5nzj8a6#BAACAwI4Vr97bqqRTW7PQ58bjolY';
      final route = InviteRoute.parse(Uri.parse(link));

      expect(route, isNotNull);
      expect(route!.link, link);
    });

    test('repairs a base with empty query and fragment markers', () {
      // The buggy localhost link was `…/?#/invite/<naddr>#<token>`; the first
      // '#' hides the route from Uri.path, so it lives in the fragment instead.
      final route = InviteRoute.parse(
        Uri.parse('http://localhost:9999/?#/invite/$_naddr#tok'),
      );

      expect(route, isNotNull);
      expect(route!.link, 'http://localhost:9999/invite/$_naddr#tok');
      expect(route.returnPath, '/');
    });

    test('rejects a link without the fragment token', () {
      expect(
        InviteRoute.parse(Uri.parse('https://app.example/invite/$_naddr')),
        isNull,
      );
    });

    test('rejects non-invite routes and malformed locators', () {
      expect(
        InviteRoute.parse(Uri.parse('https://app.example/channel/abc#tok')),
        isNull,
      );
      expect(
        InviteRoute.parse(Uri.parse('https://app.example/invite/abc#tok')),
        isNull,
      );
    });
  });

  group('Invite.withBase', () {
    const invite = Invite(
      link: '$_naddr#tok',
      locator: _naddr,
      fragment: 'tok',
      signer: 'signer',
    );

    test('renders the shareable URL from the bare locator form', () {
      expect(
        invite.withBase('https://app.example/').link,
        'https://app.example/invite/$_naddr#tok',
      );
    });

    test('drops stray query and fragment markers from the base', () {
      // `Uri.replace(query: '', fragment: '')` leaves `?#` behind. A raw base
      // concatenation would mint `<base>?#/invite/...`, where the first `#`
      // hides the /invite/ path from both the browser and chat linkifiers.
      expect(
        invite.withBase('http://localhost:9999/?').link,
        'http://localhost:9999/invite/$_naddr#tok',
      );
      expect(
        invite.withBase('http://localhost:9999/?#').link,
        'http://localhost:9999/invite/$_naddr#tok',
      );
      expect(
        invite.withBase('https://app.example/concord/?x=1#y').link,
        'https://app.example/concord/invite/$_naddr#tok',
      );
    });

    test('keeps the bare form without a base (native fallback)', () {
      expect(invite.withBase('').link, '$_naddr#tok');
    });
  });
}
