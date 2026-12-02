import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';

/// showProfileSheet opens the read-only profile for [pubkey] as a modal bottom
/// sheet: avatar, name, nip05, about, and a copyable npub. Pass [profile] when
/// the caller already holds kind-0 metadata so the sheet paints on the first
/// frame; it is still refreshed from [api]. [community] scopes the lookup to that
/// community's relays (empty queries the configured relays).
Future<void> showProfileSheet(
  BuildContext context, {
  required ConcordApi api,
  required String pubkey,
  Profile? profile,
  String community = '',
}) {
  if (pubkey.isEmpty) return Future<void>.value();
  return showModalBottomSheet<void>(
    context: context,
    showDragHandle: true,
    builder: (_) => ProfileSheet(
      api: api,
      pubkey: pubkey,
      profile: profile,
      community: community,
    ),
  );
}

/// ProfileSheet is the modal wrapper around [ProfileView]: the same profile
/// content in a scrollable bottom sheet.
class ProfileSheet extends StatelessWidget {
  const ProfileSheet({
    super.key,
    required this.api,
    required this.pubkey,
    this.profile,
    this.community = '',
  });

  final ConcordApi api;
  final String pubkey;

  /// Known kind-0 metadata, painted immediately while [api] is queried.
  final Profile? profile;

  /// Community whose relays are queried for metadata; empty uses the configured
  /// relays.
  final String community;

  @override
  Widget build(BuildContext context) {
    return SafeArea(
      top: false,
      child: SingleChildScrollView(
        padding: const EdgeInsets.fromLTRB(24, 0, 24, 24),
        child: ProfileView(
          api: api,
          pubkey: pubkey,
          profile: profile,
          community: community,
        ),
      ),
    );
  }
}

/// ProfileView is the read-only profile content for one author: avatar, name,
/// nip05, about, and a copyable npub. It renders whatever kind-0 metadata is
/// known and resolves the rest from the engine, so a caller that only holds a
/// pubkey still shows a name and avatar. It is embedded directly in a member
/// action sheet header and the account menu header, and wrapped by
/// [ProfileSheet] for the modal.
class ProfileView extends StatefulWidget {
  const ProfileView({
    super.key,
    required this.api,
    required this.pubkey,
    this.profile,
    this.community = '',
    this.nameColor,
    this.badgesBuilder,
  });

  final ConcordApi api;
  final String pubkey;

  /// Known kind-0 metadata, painted immediately while [api] is queried.
  final Profile? profile;

  /// Community whose relays are queried for metadata; empty uses the configured
  /// relays.
  final String community;

  /// Optional name tint. The member sheet passes the member's role color so it
  /// matches the color used in the member list.
  final Color? nameColor;

  /// Optional badges under the name, built from the currently resolved profile
  /// so the NIP-24 Bot flag appears even when it arrives after the first frame.
  final Widget Function(BuildContext context, Profile? profile)? badgesBuilder;

  @override
  State<ProfileView> createState() => _ProfileViewState();
}

class _ProfileViewState extends State<ProfileView> {
  late Profile? _profile = widget.profile;
  bool _loading = true;

  @override
  void initState() {
    super.initState();
    _resolve();
  }

  /// _resolve refreshes the metadata from the engine. A missing result leaves the
  /// initial [ProfileView.profile] (or the npub fallback) in place.
  Future<void> _resolve() async {
    try {
      final resolved = await widget.api.profiles(
        community: widget.community,
        pubkeys: <String>[widget.pubkey],
      );
      if (!mounted) return;
      setState(() {
        _profile = resolved[widget.pubkey] ?? _profile;
        _loading = false;
      });
    } catch (_) {
      if (mounted) setState(() => _loading = false);
    }
  }

  /// _npub is the full NIP-19 bech32 public key, falling back to the raw pubkey
  /// when it is not a 64-hex key (test fixtures and truncated keys).
  String get _npub {
    final encoded = encodeNpub(widget.pubkey);
    return encoded.isEmpty ? widget.pubkey : encoded;
  }

  /// _openMention opens a profile mentioned in the bio. The author's own key is
  /// ignored: the sheet is already showing that profile, so a self-reference
  /// would only stack another copy of it.
  void _openMention(String pubkey) {
    if (pubkey == widget.pubkey) return;
    showProfileSheet(
      context,
      api: widget.api,
      pubkey: pubkey,
      community: widget.community,
    );
  }

  Future<void> _copyNpub() async {
    final l = AppLocalizations.of(context);
    final messenger = ScaffoldMessenger.of(context);
    await Clipboard.setData(ClipboardData(text: _npub));
    messenger.showSnackBar(SnackBar(content: Text(l.copied)));
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final profile = _profile;
    final name = authorLabel(widget.pubkey, profile);
    final nip05 = profile?.nip05 ?? '';
    final about = profile?.about ?? '';
    final badges = widget.badgesBuilder?.call(context, profile);

    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        UserAvatar(pubkey: widget.pubkey, profile: profile, radius: 40),
        const SizedBox(height: 12),
        Text(
          name.name,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          textAlign: TextAlign.center,
          style: theme.textTheme.titleLarge?.copyWith(
            color: widget.nameColor,
            fontWeight: name.placeholder ? FontWeight.normal : FontWeight.bold,
          ),
        ),
        if (badges != null) ...[const SizedBox(height: 6), badges],
        if (nip05.isNotEmpty) ...[
          const SizedBox(height: 4),
          Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(Icons.verified, size: 14, color: theme.colorScheme.primary),
              const SizedBox(width: 4),
              Flexible(
                child: Text(
                  nip05,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: theme.colorScheme.primary,
                  ),
                ),
              ),
            ],
          ),
        ],
        if (_loading && profile == null) ...[
          const SizedBox(height: 16),
          LoadingStatus(compact: true, label: l.loadingProfile),
        ],
        if (about.isNotEmpty) ...[
          const SizedBox(height: 20),
          Align(
            alignment: Alignment.centerLeft,
            child: Text(
              l.profileAbout,
              style: theme.textTheme.labelMedium?.copyWith(
                color: AppTheme.muted(context),
              ),
            ),
          ),
          const SizedBox(height: 4),
          Align(
            alignment: Alignment.centerLeft,
            child: MessageBody(
              content: about,
              style: theme.textTheme.bodyMedium,
              onResolveMention: (pubkey) => widget.api.mentionLabel(
                pubkey,
                community: widget.community,
              ),
              onOpenMention: _openMention,
            ),
          ),
        ],
        const SizedBox(height: 20),
        _buildKeyBlock(l, theme),
      ],
    );
  }

  /// _buildKeyBlock is the copyable public-key row: the npub label above a
  /// selectable npub and a copy affordance.
  Widget _buildKeyBlock(AppLocalizations l, ThemeData theme) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          l.npubLabel,
          style: theme.textTheme.labelMedium?.copyWith(
            color: AppTheme.muted(context),
          ),
        ),
        const SizedBox(height: 4),
        Container(
          padding: const EdgeInsets.only(left: 10, right: 2),
          decoration: BoxDecoration(
            color: theme.colorScheme.surfaceContainerHighest,
            borderRadius: BorderRadius.circular(8),
          ),
          child: Row(
            children: [
              Expanded(
                child: SelectableText(
                  _npub,
                  maxLines: 1,
                  style: theme.textTheme.bodySmall,
                ),
              ),
              IconButton(
                key: const Key('profile-copy-npub'),
                tooltip: l.profileCopyPublicKey,
                visualDensity: VisualDensity.compact,
                icon: const Icon(Icons.copy, size: 18),
                onPressed: _copyNpub,
              ),
            ],
          ),
        ),
      ],
    );
  }
}
