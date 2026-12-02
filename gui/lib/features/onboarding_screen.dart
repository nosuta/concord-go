import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/nip07/nip07.dart';

/// OnboardingScreen is the identity-entry screen: it is the first-run screen
/// (shown until at least one local account exists) and is also pushed over the
/// shell to add another account (`AppShell._addAccount`), so both paths share
/// one implementation and never drift.
class OnboardingScreen extends StatefulWidget {
  const OnboardingScreen({
    super.key,
    required this.api,
    required this.onAccountChanged,
    this.isNip07Available = nip07Available,
    this.getNip07PublicKey = nip07PublicKey,
  });

  final ConcordApi api;
  final VoidCallback onAccountChanged;

  /// Injected so widget tests can drive the NIP-07 flow without a browser
  /// extension; production uses the conditional-import defaults.
  final bool Function() isNip07Available;
  final Future<String?> Function() getNip07PublicKey;

  @override
  State<OnboardingScreen> createState() => _OnboardingScreenState();
}

/// _BusyStage names the work a login button is waiting on, so the waiting state
/// says what is happening instead of showing a bare spinner.
enum _BusyStage { none, creating, importing, extension, bunker }

class _OnboardingScreenState extends State<OnboardingScreen> {
  final TextEditingController _secret = TextEditingController();
  bool _busy = false;
  _BusyStage _stage = _BusyStage.none;
  String? _error;

  /// _setBusy enters or leaves the waiting state, keeping the stage that the
  /// busy label renders.
  void _setBusy(bool busy, [_BusyStage stage = _BusyStage.none]) {
    if (!mounted) return;
    setState(() {
      _busy = busy;
      _stage = busy ? stage : _BusyStage.none;
    });
  }

  /// _busyLabel is the line under the login form while a request is in flight.
  String _busyLabel(AppLocalizations l) {
    switch (_stage) {
      case _BusyStage.creating:
        return l.creatingAccount;
      case _BusyStage.importing:
        return l.importingKey;
      case _BusyStage.extension:
        return l.waitingForExtension;
      case _BusyStage.bunker:
        return l.waitingForBunker;
      case _BusyStage.none:
        return l.loadingAccount;
    }
  }

  @override
  void dispose() {
    _secret.dispose();
    super.dispose();
  }

  /// _loginNip07 registers the account a NIP-07 browser extension exposes.
  /// The secret stays in the extension; only its pubkey reaches the engine.
  Future<void> _loginNip07() async {
    setState(() {
      _busy = true;
      _stage = _BusyStage.extension;
      _error = null;
    });
    try {
      final pubkey = await widget.getNip07PublicKey();
      if (!mounted) return;
      if (pubkey == null) {
        setState(() {
          _error = AppLocalizations.of(context).nip07Unavailable;
          _busy = false;
          _stage = _BusyStage.none;
        });
        return;
      }
      if (widget.api.isActiveAccount(pubkey)) {
        // Logging in with the active account would clear the UI caches without
        // changing the shell key, leaving the community rail empty.
        setState(() {
          _error = AppLocalizations.of(context).nip07AlreadyLoggedIn;
        });
        return;
      }
      await _applyAccountDefaults();
      await widget.api.loginNip07(pubkey);
      if (!mounted) return;
      widget.onAccountChanged();
    } catch (error) {
      if (!mounted) return;
      setState(
        () => _error = AppLocalizations.of(context).nip07LoginFailed('$error'),
      );
    } finally {
      _setBusy(false);
    }
  }

  /// _applyAccountDefaults seeds the curated relay/broker set before the first
  /// identity is created, imported, or logged in, so a brand-new account starts
  /// on the Concord defaults instead of the engine bootstrap fallback. It runs
  /// only for the first identity on this device, so adding another account
  /// never clobbers the user's configured relays. An empty [ConcordApi.relays]
  /// means offline mode (the integration test injects it), so nothing is seeded.
  Future<void> _applyAccountDefaults() async {
    if (widget.api.relays.isEmpty || widget.api.accounts.isNotEmpty) return;
    final settings = widget.api.settings;
    await widget.api.setSettings(
      relays: accountDefaultOutboxRelays,
      inboxRelays: accountDefaultInboxRelays,
      dmRelays: accountDefaultDmRelays,
      theme: settings.theme,
      locale: settings.locale,
      broker: accountDefaultBroker,
      inviteLinkBase: settings.inviteLinkBase,
    );
  }

  Future<void> _run(
    Future<void> Function() action, {
    required _BusyStage stage,
  }) async {
    setState(() {
      _busy = true;
      _stage = stage;
      _error = null;
    });
    try {
      await action();
      if (!mounted) return;
      widget.onAccountChanged();
    } catch (error) {
      if (!mounted) return;
      setState(() => _error = '$error');
    } finally {
      _setBusy(false);
    }
  }

  /// _importOrBunker imports a secret key, or logs in to a NIP-46 remote signer
  /// when the field holds a bunker:// URI. The prefix decides which, so the
  /// form stays a single input like the rest of the key field.
  ///
  /// Anything that is neither a valid nsec nor a bunker:// URI is rejected
  /// before any engine call: the field used to forward arbitrary text to
  /// `importSecret`, which silently zero-padded short hex strings into a valid
  /// (but useless) key and logged the user in with a garbage identity.
  Future<void> _importOrBunker() async {
    final value = _secret.text.trim();
    if (value.startsWith('bunker://')) {
      setState(() {
        _busy = true;
        _stage = _BusyStage.bunker;
        _error = null;
      });
      try {
        await _applyAccountDefaults();
        await widget.api.loginBunker(value);
        if (!mounted) return;
        _secret.clear();
        widget.onAccountChanged();
      } catch (error) {
        if (!mounted) return;
        setState(
          () =>
              _error = AppLocalizations.of(context).bunkerLoginFailed('$error'),
        );
      } finally {
        _setBusy(false);
      }
      return;
    }
    if (decodeNsec(value) == null) {
      setState(() => _error = AppLocalizations.of(context).invalidNsecOrBunker);
      return;
    }
    await _run(stage: _BusyStage.importing, () async {
      await _applyAccountDefaults();
      await widget.api.importSecret(value);
      _secret.clear();
    });
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final l = AppLocalizations.of(context);
    return Scaffold(
      appBar: AppBar(title: Text(l.appTitle)),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: SingleChildScrollView(
            padding: const EdgeInsets.all(24),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Text(l.appTitle, style: theme.textTheme.headlineMedium),
                const SizedBox(height: 8),
                Text(l.onboardingTagline, style: theme.textTheme.bodyMedium),
                const SizedBox(height: 24),
                if (widget.isNip07Available()) ...[
                  FilledButton.icon(
                    onPressed: _busy ? null : _loginNip07,
                    icon: const Icon(Icons.extension),
                    label: Text(l.loginWithNip07),
                  ),
                  const SizedBox(height: 24),
                ],
                FilledButton.icon(
                  key: const Key('onboarding-generate'),
                  onPressed: _busy
                      ? null
                      : () => _run(stage: _BusyStage.creating, () async {
                          await _applyAccountDefaults();
                          await widget.api.generateIdentity();
                        }),
                  icon: const Icon(Icons.person_add_alt),
                  label: Text(l.generateIdentity),
                ),
                const SizedBox(height: 24),
                const Divider(),
                const SizedBox(height: 8),
                TextField(
                  key: const Key('onboarding-secret'),
                  controller: _secret,
                  obscureText: true,
                  // Rebuild on every keystroke so the import button reflects
                  // whether the field has content, and let Enter submit.
                  onChanged: (_) => setState(() {}),
                  onSubmitted: (_) {
                    if (!_busy && _secret.text.trim().isNotEmpty) {
                      _importOrBunker();
                    }
                  },
                  decoration: InputDecoration(labelText: l.secretOrBunker),
                ),
                const SizedBox(height: 12),
                OutlinedButton.icon(
                  key: const Key('onboarding-login'),
                  onPressed: _busy || _secret.text.trim().isEmpty
                      ? null
                      : _importOrBunker,
                  icon: const Icon(Icons.download),
                  label: Text(l.logIn),
                ),
                if (_busy) ...[
                  const SizedBox(height: 16),
                  Center(
                    child: LoadingStatus(
                      compact: true,
                      label: _busyLabel(AppLocalizations.of(context)),
                    ),
                  ),
                ],
                if (_error != null) ...[
                  const SizedBox(height: 16),
                  Text(
                    _error!,
                    style: TextStyle(color: theme.colorScheme.error),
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
