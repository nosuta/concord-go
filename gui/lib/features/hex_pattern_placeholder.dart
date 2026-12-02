import 'package:material_ui/material_ui.dart';
import 'package:hexpattern/hexpattern.dart';

import 'package:concord/features/app_theme.dart';

/// HexPatternPlaceholder paints the deterministic Nostr "key shape" for a
/// 64-char hex seed (a pubkey or community id), used when no avatar image is
/// available (GUI-52). The shape is stable for a given seed, so users can
/// recognise an author or community without a picture.
///
/// The shape always uses [AppTheme.placeholder], which adapts to the light/dark
/// theme so the thin stroke stays legible, instead of hexpattern's seed-derived
/// colors or a role-specific color (GUI-59). A malformed seed — an invalid key,
/// not a real account — renders a warning icon.
class HexPatternPlaceholder extends StatelessWidget {
  const HexPatternPlaceholder({
    super.key,
    required this.seed,
    required this.size,
    this.borderRadius,
  });

  final String seed;
  final double size;

  /// When null the placeholder is clipped to a circle (user avatars); a radius
  /// clips it to a rounded square (community icons).
  final BorderRadius? borderRadius;

  /// _patternScale shrinks the painted square to the largest one that fits
  /// inside a circle of [size] (1/√2), so the key shape reads smaller than a
  /// full avatar image instead of filling the whole tile.
  static const double _patternScale = 0.7;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final Widget content;
    if (_isHex64(seed)) {
      final shapeColor = AppTheme.placeholder(context);
      final pattern = HexPattern(
        // hexpattern's painter always reports shouldRepaint => false, so a
        // CustomPaint update never repaints on its own. Keying the widget by its
        // inputs forces a fresh element (and paint) when the color changes, e.g.
        // a light/dark theme switch.
        key: ValueKey<String>('$seed|${shapeColor.toARGB32()}|$size'),
        hexKey: seed,
        height: size * _patternScale,
        widthFactor: 1.0,
        strokeWeight: 0.5,
        start: shapeColor,
        end: shapeColor,
      );
      content = Center(child: pattern);
    } else {
      content = Center(
        child: Icon(
          Icons.warning_amber_rounded,
          size: size * 0.5,
          color: theme.colorScheme.error,
        ),
      );
    }
    return SizedBox(
      width: size,
      height: size,
      child: borderRadius == null
          ? ClipOval(child: content)
          : ClipRRect(borderRadius: borderRadius!, child: content),
    );
  }
}

/// _isHex64 reports whether [value] is exactly 64 hex characters, the shape
/// hexpattern and NIP-19 keys require.
bool _isHex64(String value) =>
    value.length == 64 && RegExp(r'^[0-9a-fA-F]+$').hasMatch(value);
