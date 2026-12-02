import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/l10n/app_localizations.dart';

/// InviteRouteDialog is the URL-route counterpart of an invite card: it
/// resolves the link into a preview and lets the user join (or open an
/// already-joined community) without pasting anything. It is shown when the
/// browser opens `<base>/invite/<naddr>#<fragment>`.
class InviteRouteDialog extends StatefulWidget {
  const InviteRouteDialog({
    super.key,
    required this.api,
    required this.link,
    required this.isJoined,
    required this.onJoin,
    required this.onOpen,
  });

  final ConcordApi api;

  /// The full shareable link, including the fragment token.
  final String link;

  /// Reports whether the preview's community is already joined.
  final bool Function(String community) isJoined;

  /// Joins the community behind the link. The dialog closes on success.
  final Future<void> Function(String link) onJoin;

  /// Opens an already-joined community.
  final Future<void> Function(String community) onOpen;

  @override
  State<InviteRouteDialog> createState() => _InviteRouteDialogState();
}

class _InviteRouteDialogState extends State<InviteRouteDialog> {
  ReferencePreview? _preview;
  bool _loading = true;
  bool _joining = false;
  String? _joinError;

  @override
  void initState() {
    super.initState();
    _resolve();
  }

  /// _resolve fetches the encrypted bundle from the relays the link carries.
  /// A failure is a normal outcome (expired, revoked, unreachable, or a cold
  /// relay that outlived the preview timeout), so it is rendered as an error
  /// inside the dialog rather than thrown. The Go server retries a URL-route
  /// lookup after the relay-list sync and a short backoff; the user can also
  /// retry, or join anyway (the join path uses a longer resolve deadline).
  Future<void> _resolve() async {
    setState(() {
      _loading = true;
      _preview = null;
      _joinError = null;
      _joining = false;
    });
    try {
      final preview = await widget.api.resolveReference(
        widget.link,
        timeoutMs: 8000,
      );
      if (!mounted) return;
      setState(() {
        _preview = preview;
        _loading = false;
      });
    } catch (_) {
      if (!mounted) return;
      setState(() => _loading = false);
    }
  }

  Future<void> _join(String link) async {
    setState(() => _joining = true);
    try {
      await widget.onJoin(link);
      if (mounted) Navigator.of(context).pop();
    } catch (_) {
      if (mounted) setState(() => _joining = false);
      // The card's confirmation wrapper shows the failure snackbar.
      rethrow;
    }
  }

  /// _joinAnyway joins without a preview. It is the fallback for a slow or
  /// temporarily unreachable relay: `joinLink` resolves the same bundle with a
  /// longer deadline, and its error (if any) stays in the dialog.
  Future<void> _joinAnyway() async {
    final l = AppLocalizations.of(context);
    setState(() {
      _joining = true;
      _joinError = null;
    });
    try {
      await widget.onJoin(widget.link);
      if (mounted) Navigator.of(context).pop();
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _joining = false;
        _joinError = l.actionFailed(l.joinCommunity, '$error');
      });
    }
  }

  Future<void> _open(String community) async {
    await widget.onOpen(community);
    if (mounted) Navigator.of(context).pop();
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final preview = _preview;
    final previewError = preview?.error ?? '';
    final failed = !_loading && (preview == null || previewError.isNotEmpty);
    return AlertDialog(
      title: Text(l.joinViaInvite),
      content: SizedBox(
        width: 420,
        child: _joining
            ? Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  const LinearProgressIndicator(),
                  const SizedBox(height: 12),
                  Text(
                    l.joiningCommunity,
                    textAlign: TextAlign.center,
                    style: Theme.of(context).textTheme.bodyMedium,
                  ),
                ],
              )
            : _loading
            ? Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  Padding(
                    padding: const EdgeInsets.symmetric(vertical: 12),
                    child: LoadingStatus(
                      compact: true,
                      label: AppLocalizations.of(context).loadingInvite,
                    ),
                  ),
                  if (_joinError != null)
                    Text(
                      _joinError!,
                      textAlign: TextAlign.center,
                      style: TextStyle(
                        color: Theme.of(context).colorScheme.error,
                      ),
                    ),
                ],
              )
            : failed
            ? Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(l.inviteResolveFailed),
                  if (previewError.isNotEmpty) ...[
                    const SizedBox(height: 6),
                    Text(
                      previewError,
                      style: Theme.of(context).textTheme.bodySmall,
                    ),
                  ],
                  const SizedBox(height: 6),
                  Text(
                    l.inviteJoinWithoutPreview,
                    style: Theme.of(context).textTheme.bodySmall,
                  ),
                  if (_joinError != null) ...[
                    const SizedBox(height: 8),
                    Text(
                      _joinError!,
                      style: TextStyle(
                        color: Theme.of(context).colorScheme.error,
                      ),
                    ),
                  ],
                ],
              )
            : ReferenceCardView(
                preview: preview!,
                reference: widget.link,
                api: widget.api,
                joined: widget.isJoined(preview.community),
                onJoin: _join,
                onOpen: _open,
              ),
      ),
      actions: [
        if (_loading && !_joining)
          FilledButton(
            onPressed: _joinAnyway,
            child: Text(l.join),
          ),
        if (failed) ...[
          TextButton(
            onPressed: _joining ? null : _resolve,
            child: Text(l.retry),
          ),
          FilledButton(
            onPressed: _joining ? null : _joinAnyway,
            child: _joining
                ? const SizedBox(
                    height: 16,
                    width: 16,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  )
                : Text(l.join),
          ),
        ],
        TextButton(
          onPressed: _joining ? null : () => Navigator.of(context).pop(),
          child: Text(l.close),
        ),
      ],
    );
  }
}
