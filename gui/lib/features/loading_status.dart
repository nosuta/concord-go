import 'package:material_ui/material_ui.dart';

/// LoadingStatus is the app's waiting state for a slow load: an indeterminate
/// progress bar with a line naming what is being loaded, and an optional second
/// line with the detail that explains the wait. A bare spinner leaves the user
/// guessing during a cold first start (worker boot, account restore, community
/// fetch), so every full-area load names its step instead.
///
/// Use [compact] inside panels, footers, and cards that already sit in a
/// layout: it is a small spinner plus one muted line rather than a bar.
class LoadingStatus extends StatelessWidget {
  const LoadingStatus({
    super.key,
    required this.label,
    this.detail,
    this.compact = false,
  });

  /// What is loading right now, e.g. `Opening #general…`.
  final String label;

  /// The slower detail under [label], e.g. `Fetching the newest messages`.
  final String? detail;

  /// Inline variant for constrained places: a 16px spinner and [label].
  final bool compact;

  /// Bar width cap; the label wraps inside the same column.
  static const double maxWidth = 320;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final muted = theme.colorScheme.onSurfaceVariant;
    if (compact) {
      return Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          const SizedBox(
            width: 14,
            height: 14,
            child: CircularProgressIndicator(strokeWidth: 2),
          ),
          const SizedBox(width: 8),
          Flexible(
            child: Text(
              label,
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: theme.textTheme.bodySmall?.copyWith(color: muted),
            ),
          ),
        ],
      );
    }
    return Center(
      child: Padding(
        padding: const EdgeInsets.all(24),
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: maxWidth),
          // A live region so a screen reader announces each new step instead of
          // reading a static label once. The label text itself stays in the
          // tree, so no extra semantics label is added (it would read twice).
          child: Semantics(
            liveRegion: true,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                // Thin and rounded to match the app's flat surfaces; the theme
                // supplies the colors.
                LinearProgressIndicator(
                  minHeight: 4,
                  borderRadius: BorderRadius.circular(999),
                ),
                const SizedBox(height: 14),
                Text(
                  label,
                  textAlign: TextAlign.center,
                  style: theme.textTheme.bodyMedium,
                ),
                if (detail != null) ...[
                  const SizedBox(height: 4),
                  Text(
                    detail!,
                    textAlign: TextAlign.center,
                    style: theme.textTheme.bodySmall?.copyWith(color: muted),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }
}
