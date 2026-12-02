import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/cache/ui_cache.dart';
import 'package:concord/features/feature_flags.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/l10n/app_localizations.dart';

/// SettingsScreen edits the persisted relays, theme, and locale. Changing
/// relays rebuilds the engine's pool, so it is reached from the home screen
/// (which holds no live event stream).
class SettingsScreen extends StatefulWidget {
  const SettingsScreen({
    super.key,
    required this.api,
    required this.onThemeChanged,
    required this.onLocaleChanged,
  });

  final ConcordApi api;
  final ValueChanged<String> onThemeChanged;
  final ValueChanged<String> onLocaleChanged;

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> {
  late final TextEditingController _outbox;
  late final TextEditingController _inbox;
  late final TextEditingController _dm;
  late final TextEditingController _broker;
  late final TextEditingController _blossom;
  late final TextEditingController _inviteBase;
  late String _theme;
  late String _locale;
  bool _busy = false;

  @override
  void initState() {
    super.initState();
    _outbox = TextEditingController(
      text: widget.api.settings.relays.join('\n'),
    );
    _inbox = TextEditingController(
      text: widget.api.settings.inboxRelays.join('\n'),
    );
    _dm = TextEditingController(text: widget.api.settings.dmRelays.join('\n'));
    _broker = TextEditingController(text: widget.api.settings.broker);
    _blossom = TextEditingController(
      text: widget.api.settings.blossomServers.join('\n'),
    );
    _inviteBase = TextEditingController(
      text: widget.api.settings.inviteLinkBase,
    );
    _theme = widget.api.settings.theme.isEmpty
        ? 'system'
        : widget.api.settings.theme;
    _locale = widget.api.settings.locale.isEmpty
        ? 'system'
        : widget.api.settings.locale;
    _refresh();
  }

  /// _refresh pulls the persisted settings from the engine. The startup snapshot
  /// in [ConcordApi.settings] can be stale: the engine reconciles the account's
  /// advertised NIP-65/NIP-17 relay lists in the background after a login, and
  /// it does not push that change to the frontend. Reading on open makes the
  /// synced relays visible instead of the values cached at app start.
  Future<void> _refresh() async {
    try {
      final settings = await widget.api.getSettings();
      if (!mounted) return;
      setState(() {
        _outbox.text = settings.relays.join('\n');
        _inbox.text = settings.inboxRelays.join('\n');
        _dm.text = settings.dmRelays.join('\n');
        _broker.text = settings.broker;
        _blossom.text = settings.blossomServers.join('\n');
        _inviteBase.text = settings.inviteLinkBase;
        _theme = settings.theme.isEmpty ? 'system' : settings.theme;
        _locale = settings.locale.isEmpty ? 'system' : settings.locale;
      });
    } catch (_) {
      // Keep the startup snapshot when the refresh fails.
    }
  }

  @override
  void dispose() {
    _outbox.dispose();
    _inbox.dispose();
    _dm.dispose();
    _broker.dispose();
    _blossom.dispose();
    _inviteBase.dispose();
    super.dispose();
  }

  List<String> _parseRelays(TextEditingController controller) => controller.text
      .split(RegExp(r'[\s,]+'))
      .map((relay) => relay.trim())
      .where((relay) => relay.isNotEmpty)
      .toList();

  Future<void> _save() async {
    setState(() => _busy = true);
    try {
      final settings = await widget.api.setSettings(
        relays: _parseRelays(_outbox),
        inboxRelays: _parseRelays(_inbox),
        // The DM field is hidden with the Inbox/DM workspace, but the controller
        // still holds the persisted value. Write it back unchanged so saving
        // unrelated settings does not silently erase the user's DM relays.
        dmRelays: _parseRelays(_dm),
        theme: _theme,
        locale: _locale,
        broker: _broker.text.trim(),
        blossomServers: _parseRelays(_blossom),
        inviteLinkBase: _inviteBase.text.trim(),
      );
      widget.onThemeChanged(settings.theme);
      widget.onLocaleChanged(settings.locale);
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.settingsSaved)));
    } catch (error) {
      if (!mounted) return;
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.saveFailed('$error'))));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return Scaffold(
      appBar: AppBar(title: Text(l.settings)),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          Text(l.outboxRelays, style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 4),
          Text(
            l.outboxRelaysHelp,
            style: Theme.of(context).textTheme.bodySmall,
          ),
          const SizedBox(height: 8),
          TextField(
            key: const Key('settings-outbox'),
            controller: _outbox,
            maxLines: 6,
            decoration: const InputDecoration(),
          ),
          const SizedBox(height: 24),
          Text(l.inboxRelays, style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 4),
          Text(l.inboxRelaysHelp, style: Theme.of(context).textTheme.bodySmall),
          const SizedBox(height: 8),
          TextField(
            key: const Key('settings-inbox'),
            controller: _inbox,
            maxLines: 6,
            decoration: const InputDecoration(),
          ),
          // DM relays belong to the gated Inbox/DM workspace. Keep the field
          // behind the flag so flipping it back restores the exact UI.
          if (inboxFeatureEnabled) ...[
            const SizedBox(height: 24),
            Text(l.dmRelays, style: Theme.of(context).textTheme.titleMedium),
            const SizedBox(height: 4),
            Text(l.dmRelaysHelp, style: Theme.of(context).textTheme.bodySmall),
            const SizedBox(height: 8),
            TextField(
              key: const Key('settings-dm'),
              controller: _dm,
              maxLines: 6,
              decoration: const InputDecoration(),
            ),
          ],
          const SizedBox(height: 24),
          Text(l.brokerOrigin, style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 4),
          Text(l.brokerHelp, style: Theme.of(context).textTheme.bodySmall),
          const SizedBox(height: 8),
          TextField(
            key: const Key('settings-broker'),
            controller: _broker,
            decoration: InputDecoration(hintText: l.brokerHint, isDense: true),
          ),
          const SizedBox(height: 24),
          Text(
            l.inviteLinkBase,
            style: Theme.of(context).textTheme.titleMedium,
          ),
          const SizedBox(height: 4),
          Text(
            l.inviteLinkBaseHelp,
            style: Theme.of(context).textTheme.bodySmall,
          ),
          const SizedBox(height: 8),
          TextField(
            key: const Key('settings-invite-base'),
            controller: _inviteBase,
            decoration: const InputDecoration(
              hintText: 'https://app.example',
              isDense: true,
            ),
          ),
          const SizedBox(height: 24),
          Text(
            l.blossomServers,
            style: Theme.of(context).textTheme.titleMedium,
          ),
          const SizedBox(height: 4),
          Text(
            l.blossomServersHelp,
            style: Theme.of(context).textTheme.bodySmall,
          ),
          const SizedBox(height: 8),
          TextField(
            key: const Key('settings-blossom-servers'),
            controller: _blossom,
            maxLines: 4,
            decoration: const InputDecoration(
              hintText: 'https://blossom.example',
            ),
          ),
          const SizedBox(height: 24),
          Text(l.theme, style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 8),
          SegmentedButton<String>(
            segments: [
              ButtonSegment<String>(
                value: 'system',
                label: Text(l.themeSystem),
              ),
              ButtonSegment<String>(value: 'light', label: Text(l.themeLight)),
              ButtonSegment<String>(value: 'dark', label: Text(l.themeDark)),
            ],
            selected: <String>{_theme},
            onSelectionChanged: (selection) =>
                setState(() => _theme = selection.first),
          ),
          const SizedBox(height: 24),
          Text(l.language, style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 8),
          SegmentedButton<String>(
            segments: [
              ButtonSegment<String>(
                value: 'system',
                label: Text(l.languageSystem),
              ),
              ButtonSegment<String>(
                value: 'en',
                label: Text(l.languageEnglish),
              ),
              ButtonSegment<String>(
                value: 'ja',
                label: Text(l.languageJapanese),
              ),
            ],
            selected: <String>{_locale},
            onSelectionChanged: (selection) =>
                setState(() => _locale = selection.first),
          ),
          const SizedBox(height: 24),
          Align(
            alignment: Alignment.centerRight,
            child: FilledButton(
              onPressed: _busy ? null : _save,
              child: _busy
                  ? const SizedBox(
                      height: 16,
                      width: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : Text(l.save),
            ),
          ),
          const Divider(height: 48),
          Text(l.account, style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 4),
          Text(
            '${l.activeAccount}: ${shortNpub(widget.api.activeAccount)}',
            style: Theme.of(context).textTheme.bodySmall,
          ),
          const SizedBox(height: 8),
          Align(
            alignment: Alignment.centerLeft,
            child: OutlinedButton.icon(
              key: const Key('settings-backup-key'),
              onPressed: _backupKey,
              icon: const Icon(Icons.key_outlined),
              label: Text(l.backupKey),
            ),
          ),
          const SizedBox(height: 4),
          Text(l.backupKeyHelp, style: Theme.of(context).textTheme.bodySmall),
          const SizedBox(height: 16),
          Align(
            alignment: Alignment.centerLeft,
            child: OutlinedButton.icon(
              key: const Key('settings-delete-account'),
              style: OutlinedButton.styleFrom(
                foregroundColor: Theme.of(context).colorScheme.error,
              ),
              onPressed: _deleteAccount,
              icon: const Icon(Icons.delete_outline),
              label: Text(l.deleteAccount),
            ),
          ),
        ],
      ),
    );
  }

  /// _backupKey reveals the active account's nsec behind an explicit warning.
  /// The secret crosses the RPC boundary only for this deliberate backup.
  Future<void> _backupKey() async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.backupWarningTitle),
        content: Text(l.backupWarningBody),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            key: const Key('settings-backup-reveal'),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.reveal),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    try {
      final nsec = await widget.api.exportSecret(widget.api.activeAccount);
      if (!mounted) return;
      await _showSecret(nsec);
    } catch (error) {
      if (!mounted) return;
      final message = '$error'.contains('external signer')
          ? l.backupUnavailable
          : l.actionFailed(l.backupKey, '$error');
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(message)));
    }
  }

  /// _showSecret displays the nsec with a copy action. It is never logged.
  Future<void> _showSecret(String nsec) async {
    final l = AppLocalizations.of(context);
    await showDialog<void>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.nsecLabel),
        content: SelectableText(nsec, key: const Key('settings-nsec')),
        actions: [
          TextButton(
            onPressed: () async {
              await Clipboard.setData(ClipboardData(text: nsec));
              if (!dialogContext.mounted) return;
              ScaffoldMessenger.of(
                dialogContext,
              ).showSnackBar(SnackBar(content: Text(l.copied)));
            },
            child: Text(l.copy),
          ),
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(),
            child: Text(l.close),
          ),
        ],
      ),
    );
  }

  /// _deleteAccount removes the active account after a strong confirmation and
  /// returns to the previous screen, which reloads the account list.
  Future<void> _deleteAccount() async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.deleteAccountTitle),
        content: Text(l.deleteAccountBody),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            key: const Key('settings-delete-confirm'),
            style: FilledButton.styleFrom(
              backgroundColor: Theme.of(dialogContext).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.deleteAccount),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    setState(() => _busy = true);
    try {
      await widget.api.deleteAccount(widget.api.activeAccount);
      clearUiCaches();
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.accountDeleted)));
      Navigator.of(context).pop();
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.actionFailed(l.deleteAccount, '$error'))),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }
}
