import 'package:material_ui/material_ui.dart';

/// AppTheme centralizes the Material theme so the whole look can be retuned
/// from one place. `main.dart` mounts [light] / [dark]; widgets that need a
/// color the ColorScheme does not cover (the key-shape placeholder) ask the
/// helpers here instead of hardcoding values.
///
/// The design follows shadcn/ui's neutral ("zinc") theme: flat surfaces with a
/// single hairline border, near-black primary actions, a small corner radius,
/// and muted secondary text. The values mirror shadcn's CSS custom properties
/// (background, foreground, card, muted, border, primary, destructive, ring),
/// mapped onto Material's ColorScheme roles so existing widgets keep working.
/// To retheme: change one of the palette constants in [_scheme] or the radius
/// constants below.
class AppTheme {
  AppTheme._();

  /// radius is the shadcn `--radius` (0.5rem): cards, dialogs, menus, and
  /// larger surfaces. [radiusSmall] is the input/button step (rounded-md).
  static const double radius = 8;
  static const double radiusSmall = 6;

  /// seed is the tonal-palette seed. The shadcn tokens in [_scheme] override
  /// every semantic role, so this only fills roles the palette does not name;
  /// it is neutral gray on purpose so a forgotten role stays gray, not purple.
  static const Color seed = Color(0xFF71717A);

  /// lightBackground is the light theme's page background. Kept as a public
  /// constant because GUI-59 pins the light page to pure white.
  static const Color lightBackground = Color(0xFFFFFFFF);

  /// light is the shadcn light theme.
  static ThemeData get light => _theme(Brightness.light);

  /// dark is the shadcn dark theme.
  static ThemeData get dark => _theme(Brightness.dark);

  /// _scheme builds the neutral shadcn palette for [brightness]. The base is a
  /// neutral seed so any role this method forgets to override stays gray rather
  /// than picking up Material's default purple.
  static ColorScheme _scheme(Brightness brightness) {
    final dark = brightness == Brightness.dark;

    // shadcn zinc tokens (https://ui.shadcn.com/docs/theming).
    final background = dark ? const Color(0xFF09090B) : lightBackground;
    final foreground = dark ? const Color(0xFFFAFAFA) : const Color(0xFF09090B);
    final muted = dark ? const Color(0xFF27272A) : const Color(0xFFF4F4F5);
    final mutedForeground = dark
        ? const Color(0xFFA1A1AA)
        : const Color(0xFF71717A);
    final border = dark ? const Color(0xFF27272A) : const Color(0xFFE4E4E7);
    final primary = dark ? const Color(0xFFFAFAFA) : const Color(0xFF18181B);
    final onPrimary = dark ? const Color(0xFF18181B) : const Color(0xFFFAFAFA);
    final destructive = dark
        ? const Color(0xFFF87171)
        : const Color(0xFFEF4444);

    return ColorScheme.fromSeed(
      seedColor: seed,
      brightness: brightness,
    ).copyWith(
      primary: primary,
      onPrimary: onPrimary,
      primaryContainer: primary,
      onPrimaryContainer: onPrimary,
      secondary: muted,
      onSecondary: foreground,
      secondaryContainer: muted,
      onSecondaryContainer: foreground,
      tertiary: primary,
      onTertiary: onPrimary,
      tertiaryContainer: muted,
      onTertiaryContainer: foreground,
      error: destructive,
      onError: dark ? const Color(0xFF18181B) : const Color(0xFFFAFAFA),
      errorContainer: dark ? const Color(0xFF450A0A) : const Color(0xFFFEF2F2),
      onErrorContainer: destructive,
      surface: background,
      onSurface: foreground,
      surfaceDim: dark ? background : const Color(0xFFE4E4E7),
      surfaceBright: dark ? const Color(0xFF27272A) : lightBackground,
      surfaceContainerLowest: background,
      surfaceContainerLow: dark
          ? const Color(0xFF18181B)
          : const Color(0xFFFAFAFA),
      surfaceContainer: dark ? const Color(0xFF18181B) : muted,
      surfaceContainerHigh: dark ? muted : const Color(0xFFEFEFF1),
      surfaceContainerHighest: muted,
      onSurfaceVariant: mutedForeground,
      outline: border,
      outlineVariant: dark ? const Color(0xFF1F1F23) : muted,
      shadow: Colors.black,
      scrim: Colors.black,
      inverseSurface: foreground,
      onInverseSurface: background,
      inversePrimary: primary,
      surfaceTint: Colors.transparent,
    );
  }

  static ThemeData _theme(Brightness brightness) {
    final scheme = _scheme(brightness);
    final isDark = brightness == Brightness.dark;
    final base = ThemeData(
      colorScheme: scheme,
      useMaterial3: true,
      brightness: brightness,
      // Flat, border-driven surfaces: no elevation tint anywhere.
      applyElevationOverlayColor: false,
      scaffoldBackgroundColor: scheme.surface,
      canvasColor: scheme.surface,
      cardColor: scheme.surface,
      dividerColor: scheme.outline,
      disabledColor: scheme.onSurface.withValues(alpha: 0.38),
      unselectedWidgetColor: scheme.onSurfaceVariant,
      hintColor: scheme.onSurfaceVariant,
      splashColor: scheme.surfaceContainerHigh,
      highlightColor: scheme.surfaceContainerHigh,
      hoverColor: scheme.surfaceContainer,
      focusColor: scheme.surfaceContainerHigh,
      primaryColor: scheme.primary,
    );

    final textTheme = _textTheme(base.textTheme);
    final inputBorder = OutlineInputBorder(
      borderRadius: BorderRadius.circular(radiusSmall),
      borderSide: BorderSide(color: scheme.outline),
    );

    return base.copyWith(
      textTheme: textTheme,
      primaryTextTheme: textTheme.apply(
        bodyColor: scheme.onPrimary,
        displayColor: scheme.onPrimary,
      ),
      iconTheme: IconThemeData(color: scheme.onSurfaceVariant, size: 20),
      appBarTheme: AppBarTheme(
        backgroundColor: scheme.surface,
        foregroundColor: scheme.onSurface,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
        scrolledUnderElevation: 0,
        centerTitle: false,
        titleTextStyle: textTheme.titleMedium,
        iconTheme: IconThemeData(color: scheme.onSurfaceVariant, size: 20),
        actionsIconTheme: IconThemeData(
          color: scheme.onSurfaceVariant,
          size: 20,
        ),
        shape: Border(bottom: BorderSide(color: scheme.outline)),
      ),
      inputDecorationTheme: InputDecorationThemeData(
        filled: false,
        isDense: true,
        contentPadding: const EdgeInsets.symmetric(
          horizontal: 12,
          vertical: 10,
        ),
        border: inputBorder,
        enabledBorder: inputBorder,
        disabledBorder: inputBorder.copyWith(
          borderSide: BorderSide(color: scheme.outlineVariant),
        ),
        focusedBorder: inputBorder.copyWith(
          borderSide: BorderSide(color: scheme.primary, width: 1.5),
        ),
        errorBorder: inputBorder.copyWith(
          borderSide: BorderSide(color: scheme.error),
        ),
        focusedErrorBorder: inputBorder.copyWith(
          borderSide: BorderSide(color: scheme.error, width: 1.5),
        ),
        hintStyle: TextStyle(color: scheme.onSurfaceVariant),
        labelStyle: TextStyle(color: scheme.onSurfaceVariant),
        floatingLabelStyle: TextStyle(color: scheme.onSurface),
        helperStyle: TextStyle(color: scheme.onSurfaceVariant, fontSize: 12),
        errorStyle: TextStyle(color: scheme.error, fontSize: 12),
        prefixIconColor: scheme.onSurfaceVariant,
        suffixIconColor: scheme.onSurfaceVariant,
      ),
      filledButtonTheme: FilledButtonThemeData(
        style: FilledButton.styleFrom(
          foregroundColor: scheme.onPrimary,
          backgroundColor: scheme.primary,
          disabledForegroundColor: scheme.onSurfaceVariant,
          disabledBackgroundColor: scheme.surfaceContainerHigh,
          elevation: 0,
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
          minimumSize: const Size(0, 36),
          textStyle: textTheme.labelLarge,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(radiusSmall),
          ),
        ),
      ),
      outlinedButtonTheme: OutlinedButtonThemeData(
        style: OutlinedButton.styleFrom(
          foregroundColor: scheme.onSurface,
          disabledForegroundColor: scheme.onSurfaceVariant,
          side: BorderSide(color: scheme.outline),
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
          minimumSize: const Size(0, 36),
          textStyle: textTheme.labelLarge,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(radiusSmall),
          ),
        ),
      ),
      textButtonTheme: TextButtonThemeData(
        style: TextButton.styleFrom(
          foregroundColor: scheme.onSurface,
          disabledForegroundColor: scheme.onSurfaceVariant,
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
          minimumSize: const Size(0, 36),
          textStyle: textTheme.labelLarge,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(radiusSmall),
          ),
        ),
      ),
      iconButtonTheme: IconButtonThemeData(
        style: IconButton.styleFrom(
          foregroundColor: scheme.onSurfaceVariant,
          disabledForegroundColor: scheme.onSurface.withValues(alpha: 0.38),
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(radiusSmall),
          ),
        ),
      ),
      floatingActionButtonTheme: FloatingActionButtonThemeData(
        // The jump-to-bottom button is a quiet navigation affordance, not a
        // primary call to action: it sits on a surface lifted toward onSurface
        // instead of the near-black (light) / near-white (dark) primary
        // container, which read as a hard chip next to chat text.
        backgroundColor: _controlSurface(scheme),
        foregroundColor: _onControlSurface(scheme),
      ),
      cardTheme: CardThemeData(
        color: scheme.surface,
        surfaceTintColor: Colors.transparent,
        shadowColor: Colors.transparent,
        elevation: 0,
        clipBehavior: Clip.antiAlias,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(radius),
          side: BorderSide(color: scheme.outline),
        ),
      ),
      dialogTheme: DialogThemeData(
        backgroundColor: scheme.surface,
        surfaceTintColor: Colors.transparent,
        elevation: 8,
        shadowColor: Colors.black.withValues(alpha: 0.18),
        titleTextStyle: textTheme.titleLarge,
        contentTextStyle: textTheme.bodyMedium?.copyWith(
          color: scheme.onSurfaceVariant,
        ),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(radius),
          side: BorderSide(color: scheme.outline),
        ),
      ),
      popupMenuTheme: PopupMenuThemeData(
        color: scheme.surface,
        surfaceTintColor: Colors.transparent,
        elevation: 6,
        shadowColor: Colors.black.withValues(alpha: 0.16),
        textStyle: textTheme.bodyMedium,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(radiusSmall),
          side: BorderSide(color: scheme.outline),
        ),
      ),
      bottomSheetTheme: BottomSheetThemeData(
        backgroundColor: scheme.surface,
        surfaceTintColor: Colors.transparent,
        modalBackgroundColor: scheme.surface,
        elevation: 0,
        modalElevation: 0,
        shape: const RoundedRectangleBorder(
          borderRadius: BorderRadius.vertical(top: Radius.circular(radius)),
        ),
      ),
      snackBarTheme: SnackBarThemeData(
        // shadcn's toast is a dark popover in light mode and a bordered raised
        // surface in dark mode, not Material's tinted snackbar.
        backgroundColor: isDark
            ? const Color(0xFF27272A)
            : const Color(0xFF18181B),
        contentTextStyle: textTheme.bodyMedium?.copyWith(
          color: const Color(0xFFFAFAFA),
        ),
        actionTextColor: const Color(0xFFA1A1AA),
        behavior: SnackBarBehavior.floating,
        elevation: 4,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(radiusSmall),
          side: BorderSide(color: scheme.outline),
        ),
      ),
      dividerTheme: DividerThemeData(
        color: scheme.outline,
        thickness: 1,
        space: 1,
      ),
      chipTheme: ChipThemeData(
        backgroundColor: scheme.surfaceContainer,
        selectedColor: scheme.primary,
        disabledColor: scheme.surfaceContainerHigh,
        side: BorderSide(color: scheme.outline),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(radiusSmall),
        ),
        labelStyle: textTheme.labelMedium?.copyWith(color: scheme.onSurface),
        secondaryLabelStyle: textTheme.labelMedium?.copyWith(
          color: scheme.onPrimary,
        ),
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
      ),
      segmentedButtonTheme: SegmentedButtonThemeData(
        style: ButtonStyle(
          backgroundColor: WidgetStateProperty.resolveWith((states) {
            return states.contains(WidgetState.selected)
                ? scheme.surfaceContainerHigh
                : Colors.transparent;
          }),
          foregroundColor: WidgetStatePropertyAll(scheme.onSurface),
          iconColor: WidgetStatePropertyAll(scheme.onSurfaceVariant),
          side: WidgetStatePropertyAll(BorderSide(color: scheme.outline)),
          textStyle: WidgetStatePropertyAll(textTheme.labelLarge),
          shape: WidgetStatePropertyAll(
            RoundedRectangleBorder(
              borderRadius: BorderRadius.circular(radiusSmall),
            ),
          ),
        ),
      ),
      switchTheme: SwitchThemeData(
        thumbColor: WidgetStateProperty.resolveWith((states) {
          return states.contains(WidgetState.selected)
              ? scheme.onPrimary
              : scheme.onSurfaceVariant;
        }),
        trackColor: WidgetStateProperty.resolveWith((states) {
          return states.contains(WidgetState.selected)
              ? scheme.primary
              : scheme.surfaceContainerHighest;
        }),
        trackOutlineColor: WidgetStatePropertyAll(scheme.outline),
      ),
      checkboxTheme: CheckboxThemeData(
        fillColor: WidgetStateProperty.resolveWith((states) {
          return states.contains(WidgetState.selected)
              ? scheme.primary
              : Colors.transparent;
        }),
        checkColor: WidgetStatePropertyAll(scheme.onPrimary),
        side: BorderSide(color: scheme.outline),
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(4)),
      ),
      radioTheme: RadioThemeData(
        fillColor: WidgetStateProperty.resolveWith((states) {
          return states.contains(WidgetState.selected)
              ? scheme.primary
              : scheme.onSurfaceVariant;
        }),
      ),
      sliderTheme: SliderThemeData(
        activeTrackColor: scheme.primary,
        inactiveTrackColor: scheme.surfaceContainerHighest,
        thumbColor: scheme.primary,
        overlayColor: scheme.primary.withValues(alpha: 0.12),
      ),
      progressIndicatorTheme: ProgressIndicatorThemeData(
        color: scheme.primary,
        linearTrackColor: scheme.surfaceContainerHighest,
        circularTrackColor: scheme.surfaceContainerHighest,
      ),
      tooltipTheme: TooltipThemeData(
        decoration: BoxDecoration(
          color: scheme.onSurface,
          borderRadius: BorderRadius.circular(radiusSmall),
        ),
        textStyle: textTheme.bodySmall?.copyWith(color: scheme.surface),
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 6),
      ),
      listTileTheme: ListTileThemeData(
        iconColor: scheme.onSurfaceVariant,
        textColor: scheme.onSurface,
        subtitleTextStyle: textTheme.bodySmall?.copyWith(
          color: scheme.onSurfaceVariant,
        ),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(radiusSmall),
        ),
      ),
      tabBarTheme: TabBarThemeData(
        labelColor: scheme.onSurface,
        unselectedLabelColor: scheme.onSurfaceVariant,
        indicatorColor: scheme.primary,
        dividerColor: scheme.outline,
        labelStyle: textTheme.labelLarge,
        unselectedLabelStyle: textTheme.labelLarge,
        indicatorSize: TabBarIndicatorSize.tab,
      ),
      scrollbarTheme: ScrollbarThemeData(
        thumbColor: WidgetStatePropertyAll(
          scheme.onSurface.withValues(alpha: 0.25),
        ),
        thickness: const WidgetStatePropertyAll(6),
        radius: const Radius.circular(999),
      ),
      textSelectionTheme: TextSelectionThemeData(
        cursorColor: scheme.primary,
        selectionColor: scheme.primary.withValues(alpha: 0.2),
        selectionHandleColor: scheme.primary,
      ),
    );
  }

  /// _textTheme tightens Material's default type scale toward shadcn's compact
  /// 14px-first scale: tighter leading on headings, semibold titles, and no
  /// Material letter spacing.
  static TextTheme _textTheme(TextTheme base) {
    return base.copyWith(
      headlineMedium: base.headlineMedium?.copyWith(
        fontWeight: FontWeight.w600,
        letterSpacing: -0.5,
        height: 1.2,
      ),
      headlineSmall: base.headlineSmall?.copyWith(
        fontWeight: FontWeight.w600,
        letterSpacing: -0.4,
        height: 1.25,
      ),
      titleLarge: base.titleLarge?.copyWith(
        fontWeight: FontWeight.w600,
        letterSpacing: -0.2,
        height: 1.3,
      ),
      titleMedium: base.titleMedium?.copyWith(
        fontWeight: FontWeight.w600,
        letterSpacing: 0,
        height: 1.35,
      ),
      titleSmall: base.titleSmall?.copyWith(
        fontWeight: FontWeight.w600,
        letterSpacing: 0,
        height: 1.35,
      ),
      bodyLarge: base.bodyLarge?.copyWith(letterSpacing: 0, height: 1.5),
      bodyMedium: base.bodyMedium?.copyWith(letterSpacing: 0, height: 1.45),
      bodySmall: base.bodySmall?.copyWith(letterSpacing: 0, height: 1.4),
      labelLarge: base.labelLarge?.copyWith(
        fontWeight: FontWeight.w500,
        letterSpacing: 0,
      ),
      labelMedium: base.labelMedium?.copyWith(
        fontWeight: FontWeight.w500,
        letterSpacing: 0,
      ),
      labelSmall: base.labelSmall?.copyWith(
        fontWeight: FontWeight.w500,
        letterSpacing: 0,
      ),
    );
  }

  /// _controlSurface is the low-contrast fill for filled icon controls (the
  /// composer's send button, the jump-to-bottom FAB): the page surface lifted
  /// toward onSurface. The scheme's primary is near-black in light mode and
  /// near-white in dark, so a filled control in primary reads as a hard,
  /// high-contrast chip next to chat text; a surface lift stays visible without
  /// shouting.
  static Color _controlSurface(ColorScheme scheme) {
    final lift = scheme.brightness == Brightness.dark ? 0.14 : 0.08;
    return Color.alphaBlend(
      scheme.onSurface.withValues(alpha: lift),
      scheme.surface,
    );
  }

  /// _onControlSurface is the glyph color on [_controlSurface]: onSurface
  /// blended toward the fill, so the icon is legible without the full
  /// black-on-white / white-on-black contrast of onPrimary.
  static Color _onControlSurface(ColorScheme scheme) {
    return Color.alphaBlend(
      scheme.onSurface.withValues(alpha: 0.72),
      _controlSurface(scheme),
    );
  }

  /// controlSurface is [_controlSurface] for widgets that paint their own
  /// background (the theme configures the FAB from the scheme directly).
  static Color controlSurface(BuildContext context) =>
      _controlSurface(Theme.of(context).colorScheme);

  /// onControlSurface is the icon color that pairs with [controlSurface].
  static Color onControlSurface(BuildContext context) =>
      _onControlSurface(Theme.of(context).colorScheme);

  /// filledControlStyle is the [IconButton.filled] style for action buttons
  /// that should read as a quiet surface chip instead of a primary CTA — the
  /// chat and thread send buttons. IconButton's filled variant would otherwise
  /// draw them in primary/onPrimary.
  static ButtonStyle filledControlStyle(BuildContext context) =>
      IconButton.styleFrom(
        backgroundColor: controlSurface(context),
        foregroundColor: onControlSurface(context),
      );

  /// placeholder is the color of a key-shape (hexpattern) placeholder, shown
  /// when a user or community has no avatar image. It follows the theme's
  /// onSurfaceVariant so the thin stroke stays legible on both the light and
  /// dark background (GUI-59).
  static Color placeholder(BuildContext context) => muted(context);

  /// muted is the low-emphasis foreground for secondary text — timestamps,
  /// hints, and secondary labels. It follows the scheme's onSurfaceVariant so
  /// it adapts to the light/dark theme instead of a fixed gray.
  static Color muted(BuildContext context) =>
      Theme.of(context).colorScheme.onSurfaceVariant;

  /// unread is the notification/unread accent: the thread unread dot and the
  /// notification badges. It follows the scheme's error color, so retuning the
  /// theme's error retints every unread mark at once. [NotificationBadge] uses
  /// the same token.
  static Color unread(BuildContext context) =>
      Theme.of(context).colorScheme.error;

  /// callScrim is the translucent backdrop drawn over call media for overlay
  /// controls (the Call View badge). It is intentionally scheme-independent:
  /// it always darkens whatever video sits behind it.
  static const Color callScrim = Color(0x8A000000);

  /// onCallScrim is the foreground for labels drawn on [callScrim].
  static const Color onCallScrim = Color(0xFFFFFFFF);

  /// owner marks the community owner: the owner group header in the member list
  /// and the owner's name in the member list and chat. It follows the theme's
  /// onSurfaceVariant so it is a clearly legible grayscale that adapts to light
  /// and dark instead of a fixed black/white, and stays distinct from both the
  /// role palette and the muted [RoleColors.roleless] gray.
  static Color owner(BuildContext context) =>
      Theme.of(context).colorScheme.onSurfaceVariant;

  static Color members(BuildContext context) =>
      Theme.of(context).colorScheme.onSurface;
}
