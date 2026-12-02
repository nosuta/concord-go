import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_web_plugins/url_strategy.dart';
import 'package:logging/logging.dart';

import 'package:godash/bridge/bridge.dart';
import 'package:concord/api/concord_api.dart';
import 'package:concord/app_encryption_key/app_encryption_key.dart';
import 'package:concord/cache/ui_cache.dart';
import 'package:concord/features/app_reload.dart';
import 'package:concord/features/app_shell.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/invite_route.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/onboarding_screen.dart';
import 'package:concord/features/startup_failed_screen.dart';
import 'package:concord/features/worker_crashed_screen.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/l10n/delegates.dart';
import 'package:concord/nip07/nip07.dart';
import 'package:concord/platform/url_route.dart';
import 'package:concord/version/version.dart';

/// Whether Web builds opt into godash's SharedArrayBuffer stream ring. On by
/// default: the release reload freeze it once caused was the dart2wasm interop
/// cast fixed in godash (RPC_TODO R5, WEB_WASM_NOTES.md §10), and the ring is
/// ~15% faster on streams. Disable a build with
/// `--dart-define=CONCORD_SAB_RING=false` (godash default sizing 4×16 KiB).
const bool kUseSharedMemoryRing = bool.fromEnvironment(
  'CONCORD_SAB_RING',
  defaultValue: true,
);

Future<void> main() async {
  Logger.root.level = kDebugMode ? Level.CONFIG : Level.INFO;
  Logger.root.onRecord.listen((record) {
    // ignore: avoid_print
    print('Dart ${record.level.name}: ${record.time}: ${record.message}');
  });

  usePathUrlStrategy();
  WidgetsFlutterBinding.ensureInitialized();

  configureBridge();

  runApp(const ConcordApp());
}

/// configureBridge wires the godash bridge for the current platform: the app
/// encryption key, the web worker URL, and the NIP-07 signer. `main()` calls it
/// at startup; integration tests that mount [ConcordApp] directly call it too,
/// so both paths configure the bridge identically.
void configureBridge() {
  // `Uri.base.origin` is only valid for http/https (web); on native the base
  // URI is a file: URI and workerUrl is ignored by the native bridge.
  //
  // In debug builds, add a per-load cache buster: `GoBuildVersion.version` only
  // changes when godash prepare runs, so a plain `flutter run` after a Go change
  // could otherwise keep serving a cached worker.wasm (and the stale RPC
  // behaviour that comes with it). Release builds keep the stable version.
  final workerVersion = kDebugMode
      ? '${GoBuildVersion.version}-${DateTime.now().millisecondsSinceEpoch}'
      : GoBuildVersion.version;
  final workerUrl = kIsWeb
      ? '${Uri.base.origin}/worker.js?v=$workerVersion'
      : '';

  Bridge.configure(
    appEncryptionKey: AppEncryptionKey.key,
    workerUrl: workerUrl,
    // godash's SharedArrayBuffer stream ring is ~15% faster on streams. It is
    // on by default now that the release freeze (RPC_TODO R5,
    // WEB_WASM_NOTES.md §10) is fixed; disable with
    // `--dart-define=CONCORD_SAB_RING=false`.
    useSharedMemory: kUseSharedMemoryRing,
  );

  // Record the ring choice in every build's log, so a freeze report always
  // states whether the SharedArrayBuffer ring was on (RPC_TODO R5).
  Logger('concord.bridge').info('configured: sab_ring=$kUseSharedMemoryRing');

  // Register the window.nostr bridge before the engine can request a
  // signature (web only; a no-op elsewhere).
  installNip07Signer();
}

ThemeMode _themeModeFrom(String theme) {
  switch (theme) {
    case 'light':
      return ThemeMode.light;
    case 'dark':
      return ThemeMode.dark;
    default:
      return ThemeMode.system;
  }
}

/// _localeFrom maps the persisted locale preference to a MaterialApp locale.
/// "system" (or anything unknown) returns null so the platform locale wins.
Locale? _localeFrom(String locale) {
  switch (locale) {
    case 'en':
      return const Locale('en');
    case 'ja':
      return const Locale('ja');
    default:
      return null;
  }
}

class ConcordApp extends StatefulWidget {
  const ConcordApp({super.key, this.api, this.initialInvite});

  /// api overrides the engine facade. Integration tests inject a facade with
  /// no relays so the end-to-end flow stays offline and deterministic; null
  /// (the app default) uses the standard relay set.
  final ConcordApi? api;

  /// initialInvite overrides the invite link read from [Uri.base]. Widget tests
  /// cannot set the browser address bar, so they pass the link directly; null
  /// keeps the normal Web URL-route behaviour.
  final String? initialInvite;

  @override
  State<ConcordApp> createState() => _ConcordAppState();
}

class _ConcordAppState extends State<ConcordApp> {
  late final ConcordApi _api = widget.api ?? ConcordApi();
  ThemeMode _themeMode = ThemeMode.system;
  Locale? _locale;
  late final Future<void> _initialized = _api.initialize().then((_) {
    if (!mounted) return;
    setState(() {
      _themeMode = _themeModeFrom(_api.settings.theme);
      _locale = _localeFrom(_api.settings.locale);
    });
  });

  // A TinyGo -panic=trap web worker dies unrecoverably (see WEB_WASM_NOTES.md
  // §2). The bridge reports it through Bridge.fatal; show a reload prompt so the
  // app never hangs silently on a dead worker.
  bool _bridgeFatal = false;
  String? _bridgeFatalReason;

  /// An account-change callback clears the GUI caches. Re-logging into the
  /// *same* account does not change activeAccount, so the shell key alone would
  /// not remount it and the freshly cleared rail would never reload. The
  /// generation makes every such callback restart the shell.
  int _accountGeneration = 0;

  /// _pendingInvite is an invite route waiting to be shown. It survives
  /// onboarding: the link is only presented once an account exists, then the
  /// shell resolves the bundle and offers Join.
  String? _pendingInvite;

  /// _inviteReturnPath is the path on this deployment restored after an invite
  /// route is handled, so the token does not stay in the address bar.
  String _inviteReturnPath = '/';

  @override
  void initState() {
    super.initState();
    final route = InviteRoute.parse(Uri.base);
    _pendingInvite = widget.initialInvite ?? route?.link;
    _inviteReturnPath = route?.returnPath ?? '/';
    // Community media (icon/banner) is fetched and decrypted by the engine;
    // give the cache the repository it calls.
    CommunityMediaCache.api = _api;
    final bridge = Bridge();
    _bridgeFatal = bridge.fatal;
    _bridgeFatalReason = bridge.fatalReason;
    bridge.addListener(_onBridgeChanged);
    // Confirm actual ring activation (requested AND cross-origin isolated AND
    // sizes valid), not just the requested flag logged in configureBridge.
    Logger(
      'concord.bridge',
    ).info('active: sab_ring=${bridge.usesSharedMemory}');
  }

  @override
  void dispose() {
    Bridge().removeListener(_onBridgeChanged);
    super.dispose();
  }

  void _onBridgeChanged() {
    final bridge = Bridge();
    if (!bridge.fatal || _bridgeFatal || !mounted) {
      return;
    }
    setState(() {
      _bridgeFatal = true;
      _bridgeFatalReason = bridge.fatalReason;
    });
  }

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      onGenerateTitle: (context) => AppLocalizations.of(context).appTitle,
      localizationsDelegates: appLocalizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      locale: _locale,
      theme: AppTheme.light,
      darkTheme: AppTheme.dark,
      themeMode: _themeMode,
      home: _bridgeFatal
          ? WorkerCrashedScreen(reason: _bridgeFatalReason, onReload: reloadApp)
          : FutureBuilder<void>(
              future: _initialized,
              builder: (context, snapshot) {
                if (snapshot.connectionState != ConnectionState.done) {
                  // Boot is one RPC (worker start, store open, engine build,
                  // account restore), so name it as a whole instead of leaving
                  // a bare spinner on a cold first start.
                  return Scaffold(
                    body: LoadingStatus(
                      label: AppLocalizations.of(context).loadingStartingEngine,
                    ),
                  );
                }
                if (snapshot.hasError) {
                  return StartupFailedScreen(
                    error: '${snapshot.error}',
                    onReload: reloadApp,
                  );
                }
                if (_api.accounts.isEmpty) {
                  return OnboardingScreen(
                    api: _api,
                    onAccountChanged: () {
                      clearUiCaches();
                      setState(() {});
                    },
                  );
                }
                // A signed-in user starts in the workspace directly (GUI-32);
                // the account key remounts the shell when the active account
                // changes.
                return AppShell(
                  key: ValueKey('${_api.activeAccount}:$_accountGeneration'),
                  api: _api,
                  initialInvite: _pendingInvite,
                  onInviteHandled: () {
                    if (_pendingInvite == null) return;
                    replaceUrlPath(_inviteReturnPath);
                    setState(() => _pendingInvite = null);
                  },
                  onAccountChanged: () {
                    clearUiCaches();
                    _accountGeneration++;
                    setState(() {});
                  },
                  onThemeChanged: (theme) =>
                      setState(() => _themeMode = _themeModeFrom(theme)),
                  onLocaleChanged: (locale) =>
                      setState(() => _locale = _localeFrom(locale)),
                );
              },
            ),
    );
  }
}
