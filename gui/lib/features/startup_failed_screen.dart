import 'package:material_ui/material_ui.dart';

import 'package:concord/l10n/app_localizations.dart';

/// StartupFailedScreen is shown when the engine cannot start: the app database
/// cannot be opened, the worker failed to initialize, or another unrecoverable
/// startup error occurred.
///
/// The error text comes from the engine (English, with the cause). The hint
/// below it explains the recovery the user can perform — most commonly
/// releasing the local database from another tab, a leftover worker, or a
/// browser process that still holds an OPFS access handle after clearing site
/// data — and [onReload] restarts the app.
class StartupFailedScreen extends StatelessWidget {
  const StartupFailedScreen({super.key, this.error, this.onReload});

  /// The engine's error text; shown verbatim for diagnosis.
  final String? error;

  /// Called by the reload button. Null hides the button.
  final VoidCallback? onReload;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final error = this.error;
    final onReload = this.onReload;
    return Scaffold(
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Padding(
            padding: const EdgeInsets.all(24),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                Icon(
                  Icons.storage_outlined,
                  size: 48,
                  color: theme.colorScheme.error,
                ),
                const SizedBox(height: 16),
                Text(
                  l.startupFailedTitle,
                  style: theme.textTheme.titleMedium,
                  textAlign: TextAlign.center,
                ),
                if (error != null && error.isNotEmpty) ...[
                  const SizedBox(height: 12),
                  Text(
                    error,
                    style: theme.textTheme.bodySmall,
                    textAlign: TextAlign.center,
                  ),
                ],
                const SizedBox(height: 12),
                Text(
                  l.startupHint,
                  style: theme.textTheme.bodyMedium,
                  textAlign: TextAlign.center,
                ),
                if (onReload != null) ...[
                  const SizedBox(height: 20),
                  FilledButton.icon(
                    key: const Key('startup-reload'),
                    icon: const Icon(Icons.refresh),
                    label: Text(l.reloadApp),
                    onPressed: onReload,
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
