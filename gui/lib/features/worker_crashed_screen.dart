import 'package:material_ui/material_ui.dart';

import 'package:concord/l10n/app_localizations.dart';

/// Full-screen recovery prompt shown when the engine's web worker has died
/// unrecoverably (a TinyGo `-panic=trap` release worker cannot restart in
/// place). It replaces the app shell so a dead worker can never leave the UI
/// hanging silently.
///
/// [reason] is the diagnostic string the bridge captured from the worker (a Go
/// panic/trap report); it is shown so a live failure can be identified.
/// [onReload] performs the recovery — a full page reload on web.
class WorkerCrashedScreen extends StatelessWidget {
  const WorkerCrashedScreen({super.key, this.reason, this.onReload});

  final String? reason;
  final VoidCallback? onReload;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final reason = this.reason;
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
                  Icons.warning_amber_rounded,
                  size: 48,
                  color: theme.colorScheme.error,
                ),
                const SizedBox(height: 16),
                Text(
                  l.workerCrashedTitle,
                  style: theme.textTheme.titleMedium,
                  textAlign: TextAlign.center,
                ),
                const SizedBox(height: 8),
                Text(
                  l.workerCrashedBody,
                  style: theme.textTheme.bodyMedium,
                  textAlign: TextAlign.center,
                ),
                if (reason != null && reason.isNotEmpty) ...[
                  const SizedBox(height: 12),
                  Text(
                    reason,
                    style: theme.textTheme.bodySmall?.copyWith(
                      color: theme.colorScheme.onSurfaceVariant,
                    ),
                    textAlign: TextAlign.center,
                  ),
                ],
                const SizedBox(height: 24),
                FilledButton(
                  key: const Key('worker-crashed-reload'),
                  onPressed: onReload,
                  child: Text(l.reload),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
