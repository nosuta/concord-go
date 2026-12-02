import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/l10n/app_localizations.dart';

/// ConnectivityBanner warns that no relay is connected and offers a manual
/// reconnect (GUI-12). It renders nothing while the status is unknown or when
/// at least one relay is up, so it costs nothing offline-aware screens.
class ConnectivityBanner extends StatelessWidget {
  const ConnectivityBanner({
    super.key,
    required this.status,
    required this.onReconnect,
    this.reconnecting = false,
  });

  /// status is the latest engine snapshot; null means "not known yet".
  final SyncStatus? status;

  /// onReconnect is invoked by the banner's action button. It should restart
  /// the engine's live subscriptions and refresh the status.
  final Future<void> Function() onReconnect;

  /// reconnecting disables the action while a reconnect is in flight.
  final bool reconnecting;

  @override
  Widget build(BuildContext context) {
    final current = status;
    if (current == null || current.online) {
      return const SizedBox.shrink();
    }
    final l = AppLocalizations.of(context);
    final scheme = Theme.of(context).colorScheme;
    // A cooling relay is retried by itself once the connect-failure cooldown
    // ends; say so instead of leaving the banner looking hung.
    final now = DateTime.now();
    final retryAt = current.retryAt(now: now);
    final retryIn = retryAt == null ? 0 : retryAt.difference(now).inMinutes + 1;
    return Material(
      color: scheme.errorContainer,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 8, 8, 8),
        child: Row(
          children: [
            Icon(Icons.cloud_off, color: scheme.onErrorContainer, size: 20),
            const SizedBox(width: 12),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    l.offlineBanner,
                    style: TextStyle(
                      color: scheme.onErrorContainer,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                  Text(
                    retryIn > 0
                        ? l.offlineRetryIn(retryIn)
                        : l.offlineBannerHint,
                    style: TextStyle(
                      color: scheme.onErrorContainer,
                      fontSize: 12,
                    ),
                  ),
                ],
              ),
            ),
            TextButton(
              key: const Key('connectivity-reconnect'),
              onPressed: reconnecting ? null : () => onReconnect(),
              child: Text(reconnecting ? l.reconnecting : l.reconnect),
            ),
          ],
        ),
      ),
    );
  }
}
