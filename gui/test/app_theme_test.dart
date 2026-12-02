import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/features/app_theme.dart';

void main() {
  test('light theme uses a pure white background (GUI-59)', () {
    expect(AppTheme.light.scaffoldBackgroundColor, const Color(0xFFFFFFFF));
    expect(AppTheme.light.colorScheme.surface, const Color(0xFFFFFFFF));
  });

  test('uses the neutral shadcn palette (zinc)', () {
    final light = AppTheme.light.colorScheme;
    final dark = AppTheme.dark.colorScheme;

    // Near-black primary in light, near-white in dark, and hairline borders.
    expect(light.primary, const Color(0xFF18181B));
    expect(dark.primary, const Color(0xFFFAFAFA));
    expect(light.outline, const Color(0xFFE4E4E7));
    expect(dark.outline, const Color(0xFF27272A));
    expect(light.surfaceTint, Colors.transparent);
    expect(dark.surfaceTint, Colors.transparent);
  });

  test('surfaces are flat and border-driven like shadcn cards', () {
    final light = AppTheme.light;

    expect(light.cardTheme.elevation, 0);
    expect(light.cardTheme.color, light.colorScheme.surface);
    final shape = light.cardTheme.shape as RoundedRectangleBorder;
    expect(shape.side.color, light.colorScheme.outline);
    expect(shape.borderRadius, BorderRadius.circular(AppTheme.radius));

    // Inputs and buttons use the smaller shadcn radius step.
    expect(
      light.inputDecorationTheme.border,
      isA<OutlineInputBorder>().having(
        (border) => border.borderRadius,
        'borderRadius',
        BorderRadius.circular(AppTheme.radiusSmall),
      ),
    );
  });

  testWidgets(
    'placeholder follows the theme and differs between light and dark',
    (tester) async {
      late Color light;
      late Color dark;

      // A bare Theme widget avoids MaterialApp's theme cross-fade, so the color
      // is read for the theme under test rather than a half-animated one.
      Widget probe(ThemeData theme, void Function(Color) record) => Theme(
        data: theme,
        child: Builder(
          builder: (context) {
            record(AppTheme.placeholder(context));
            return const SizedBox();
          },
        ),
      );

      await tester.pumpWidget(probe(AppTheme.light, (c) => light = c));
      await tester.pumpWidget(probe(AppTheme.dark, (c) => dark = c));

      // The placeholder is the scheme's medium-emphasis foreground, so it adapts
      // automatically instead of being a fixed gray.
      expect(light, AppTheme.light.colorScheme.onSurfaceVariant);
      expect(dark, AppTheme.dark.colorScheme.onSurfaceVariant);
      expect(light, isNot(dark));
    },
  );

  testWidgets('owner color follows the theme grayscale (GUI-60)', (
    tester,
  ) async {
    late Color light;
    late Color dark;

    Widget probe(ThemeData theme, void Function(Color) record) => Theme(
      data: theme,
      child: Builder(
        builder: (context) {
          record(AppTheme.owner(context));
          return const SizedBox();
        },
      ),
    );

    await tester.pumpWidget(probe(AppTheme.light, (c) => light = c));
    await tester.pumpWidget(probe(AppTheme.dark, (c) => dark = c));

    // A theme-driven grayscale, not a fixed black/white.
    expect(light, AppTheme.light.colorScheme.onSurfaceVariant);
    expect(dark, AppTheme.dark.colorScheme.onSurfaceVariant);
    expect(light, isNot(Colors.black));
    expect(dark, isNot(Colors.white));
  });

  testWidgets('muted and unread follow the scheme (GUI-97)', (tester) async {
    late Color muted;
    late Color unread;

    await tester.pumpWidget(
      Theme(
        data: AppTheme.light,
        child: Builder(
          builder: (context) {
            muted = AppTheme.muted(context);
            unread = AppTheme.unread(context);
            return const SizedBox();
          },
        ),
      ),
    );

    expect(muted, AppTheme.light.colorScheme.onSurfaceVariant);
    expect(unread, AppTheme.light.colorScheme.error);
  });

  test('call overlay colors are centralized constants (GUI-97)', () {
    // Scheme-independent by design: they darken/lighten whatever video sits
    // behind them, so they are named constants rather than scheme tokens.
    expect(AppTheme.callScrim, isNot(AppTheme.onCallScrim));
    expect(AppTheme.onCallScrim, const Color(0xFFFFFFFF));
  });

  group('action control colors', () {
    // WCAG relative-luminance contrast ratio between two opaque colors.
    double contrast(Color a, Color b) {
      final la = a.computeLuminance();
      final lb = b.computeLuminance();
      final hi = la > lb ? la : lb;
      final lo = la > lb ? lb : la;
      return (hi + 0.05) / (lo + 0.05);
    }

    testWidgets('sit on a surface lift with a softened onSurface icon', (
      tester,
    ) async {
      late Color lightFill;
      late Color lightIcon;
      late Color darkFill;
      late Color darkIcon;

      Widget probe(
        ThemeData theme,
        void Function(Color fill, Color icon) record,
      ) => Theme(
        data: theme,
        child: Builder(
          builder: (context) {
            record(
              AppTheme.controlSurface(context),
              AppTheme.onControlSurface(context),
            );
            return const SizedBox();
          },
        ),
      );

      await tester.pumpWidget(
        probe(AppTheme.light, (fill, icon) {
          lightFill = fill;
          lightIcon = icon;
        }),
      );
      await tester.pumpWidget(
        probe(AppTheme.dark, (fill, icon) {
          darkFill = fill;
          darkIcon = icon;
        }),
      );

      for (final (theme, fill, icon) in <(ThemeData, Color, Color)>[
        (AppTheme.light, lightFill, lightIcon),
        (AppTheme.dark, darkFill, darkIcon),
      ]) {
        final scheme = theme.colorScheme;
        // The fill is the page surface nudged toward onSurface: visible, but a
        // step rather than the near-black/white primary block.
        expect(fill, isNot(scheme.surface));
        expect(fill, isNot(scheme.primary));
        expect(contrast(fill, scheme.surface), lessThan(2));
        expect(contrast(scheme.primary, scheme.surface), greaterThan(10));

        // The icon stays AA-legible on the fill and is clearly softer than the
        // onPrimary contrast the filled variant drew.
        expect(contrast(icon, fill), greaterThan(4.5));
        expect(
          contrast(icon, fill),
          lessThan(contrast(scheme.onPrimary, scheme.primary)),
        );
      }

      // The theme draws the jump-to-bottom FAB from the same pair.
      expect(
        AppTheme.light.floatingActionButtonTheme.backgroundColor,
        lightFill,
      );
      expect(
        AppTheme.light.floatingActionButtonTheme.foregroundColor,
        lightIcon,
      );
      expect(AppTheme.dark.floatingActionButtonTheme.backgroundColor, darkFill);
      expect(AppTheme.dark.floatingActionButtonTheme.foregroundColor, darkIcon);
    });
  });
}
