import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/inbox_repository.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/unread_indicator.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/platform/reload.dart';
import 'package:concord/version/release_notes.dart';

/// InboxList is the Inbox conversation list shown where the channel sidebar
/// would be. It lists one row per direct-message peer, newest first, with the
/// shared left-edge [UnreadIndicator]; the row label is bold while unread.
class InboxList extends StatelessWidget {
  const InboxList({
    super.key,
    required this.conversations,
    required this.profiles,
    required this.selectedPeer,
    required this.onSelect,
    this.onToggleMute,
    this.onToggleBlock,
    this.invites = const <InboxInvite>[],
    this.selectedInviteId,
    this.onSelectInvite,
    this.systemSelected = false,
    this.systemUnread = false,
    this.onSelectSystem,
    this.mentionsSelected = false,
    this.mentionsUnread = false,
    this.onSelectMentions,
    this.loading = false,
  });

  final List<DmConversation> conversations;
  final Map<String, Profile> profiles;

  /// Received invites, rendered as one row each.
  final List<InboxInvite> invites;
  final String? selectedInviteId;
  final ValueChanged<String>? onSelectInvite;

  /// selectedPeer is the open conversation's peer, or null.
  final String? selectedPeer;
  final ValueChanged<String> onSelect;

  /// onToggleMute / onToggleBlock back the row menu. Null hides the menu.
  final ValueChanged<DmConversation>? onToggleMute;
  final ValueChanged<DmConversation>? onToggleBlock;

  /// The fixed system-message row (release notes).
  final bool systemSelected;
  final bool systemUnread;
  final VoidCallback? onSelectSystem;

  /// The fixed mention-box row (cross-community mentions).
  final bool mentionsSelected;
  final bool mentionsUnread;
  final VoidCallback? onSelectMentions;
  final bool loading;

  /// _rows splits conversations into the normal list and the message-request
  /// section (unknown senders with no reply yet).
  List<Widget> _rows(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final normal = <DmConversation>[];
    final requests = <DmConversation>[];
    for (final conversation in conversations) {
      (conversation.request ? requests : normal).add(conversation);
    }
    Widget row(DmConversation conversation) => _InboxRow(
      conversation: conversation,
      profile: profiles[conversation.peer],
      selected: conversation.peer == selectedPeer,
      onTap: () => onSelect(conversation.peer),
      onToggleMute: onToggleMute,
      onToggleBlock: onToggleBlock,
    );
    Widget header(String label) => Padding(
      padding: const EdgeInsetsDirectional.fromSTEB(16, 12, 16, 4),
      child: Text(
        label,
        style: theme.textTheme.labelSmall?.copyWith(color: theme.hintColor),
      ),
    );
    return <Widget>[
      for (final conversation in normal) row(conversation),
      if (invites.isNotEmpty) header(l.invites),
      for (final invite in invites)
        _InviteRow(
          invite: invite,
          profiles: profiles,
          selected: invite.id == selectedInviteId,
          onTap: onSelectInvite == null
              ? null
              : () => onSelectInvite!(invite.id),
        ),
      if (requests.isNotEmpty) header(l.dmRequests),
      for (final conversation in requests) row(conversation),
    ];
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Column(
      key: const Key('inbox-list'),
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Align(
              alignment: Alignment.centerLeft,
              child: Text(l.inbox, style: theme.textTheme.titleMedium),
            ),
          ),
        ),
        const Divider(height: 1),
        if (onSelectSystem != null) ...[
          _FixedRow(
            id: 'system',
            icon: Icons.campaign_outlined,
            label: l.inboxSystem,
            selected: systemSelected,
            unread: systemUnread,
            onTap: onSelectSystem!,
          ),
          const Divider(height: 1),
        ],
        if (onSelectMentions != null) ...[
          _FixedRow(
            id: 'mentions',
            icon: Icons.alternate_email,
            label: l.inboxMentions,
            selected: mentionsSelected,
            unread: mentionsUnread,
            onTap: onSelectMentions!,
          ),
          const Divider(height: 1),
        ],
        Expanded(
          child: loading && conversations.isEmpty && invites.isEmpty
              ? LoadingStatus(label: l.loadingDms)
              : conversations.isEmpty && invites.isEmpty
              ? Center(
                  child: Padding(
                    padding: const EdgeInsets.all(16),
                    child: Text(
                      l.inboxEmpty,
                      textAlign: TextAlign.center,
                      style: theme.textTheme.bodySmall,
                    ),
                  ),
                )
              : ListView(
                  padding: const EdgeInsets.symmetric(vertical: 4),
                  children: _rows(context),
                ),
        ),
      ],
    );
  }
}

/// _InboxRow is one conversation row.
class _InboxRow extends StatefulWidget {
  const _InboxRow({
    required this.conversation,
    required this.profile,
    required this.selected,
    required this.onTap,
    this.onToggleMute,
    this.onToggleBlock,
  });

  final DmConversation conversation;
  final Profile? profile;
  final bool selected;
  final VoidCallback onTap;
  final ValueChanged<DmConversation>? onToggleMute;
  final ValueChanged<DmConversation>? onToggleBlock;

  @override
  State<_InboxRow> createState() => _InboxRowState();
}

class _InboxRowState extends State<_InboxRow> {
  bool _hovered = false;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final conversation = widget.conversation;
    final label = authorLabel(conversation.peer, widget.profile);
    final unread = conversation.unread && !conversation.muted;
    final nameStyle = theme.textTheme.bodyMedium?.copyWith(
      fontWeight: unread || label.placeholder == false
          ? FontWeight.bold
          : FontWeight.normal,
      color: label.placeholder ? theme.hintColor : null,
    );
    final preview = conversation.blocked ? l.dmBlocked : conversation.lastText;
    final previewStyle = theme.textTheme.bodySmall?.copyWith(
      color: conversation.blocked ? theme.colorScheme.error : theme.hintColor,
    );
    return MouseRegion(
      onEnter: (_) => setState(() => _hovered = true),
      onExit: (_) => setState(() => _hovered = false),
      child: InkWell(
        key: Key('inbox-row-${conversation.peer}'),
        onTap: widget.onTap,
        child: SizedBox(
          height: 56,
          child: Row(
            children: [
              UnreadIndicator(
                id: conversation.peer,
                prefix: 'inbox',
                selected: widget.selected,
                unread: unread,
                hovered: _hovered,
              ),
              Expanded(
                child: Padding(
                  padding: const EdgeInsetsDirectional.fromSTEB(8, 0, 12, 0),
                  child: Row(
                    children: [
                      UserAvatar(
                        pubkey: conversation.peer,
                        profile: widget.profile,
                        radius: 16,
                      ),
                      const SizedBox(width: 12),
                      Expanded(
                        child: Column(
                          mainAxisAlignment: MainAxisAlignment.center,
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              label.name,
                              style: nameStyle,
                              overflow: TextOverflow.ellipsis,
                            ),
                            if (preview.isNotEmpty)
                              Text(
                                preview,
                                style: previewStyle,
                                overflow: TextOverflow.ellipsis,
                              ),
                          ],
                        ),
                      ),
                      if (conversation.lastAt > 0) ...[
                        const SizedBox(width: 8),
                        Text(
                          _formatTime(context, conversation.time),
                          style: theme.textTheme.labelSmall?.copyWith(
                            color: theme.hintColor,
                          ),
                        ),
                      ],
                      if (widget.onToggleMute != null ||
                          widget.onToggleBlock != null)
                        _rowMenu(context, l, conversation),
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  /// _rowMenu is the per-conversation mute/block menu.
  Widget _rowMenu(
    BuildContext context,
    AppLocalizations l,
    DmConversation conversation,
  ) {
    return SizedBox(
      width: 28,
      child: PopupMenuButton<String>(
        key: Key('inbox-menu-${conversation.peer}'),
        iconSize: 16,
        padding: EdgeInsets.zero,
        tooltip: '',
        onSelected: (value) {
          if (value == 'mute') {
            widget.onToggleMute?.call(conversation);
          } else if (value == 'block') {
            widget.onToggleBlock?.call(conversation);
          }
        },
        itemBuilder: (context) => <PopupMenuEntry<String>>[
          if (widget.onToggleMute != null)
            PopupMenuItem<String>(
              value: 'mute',
              child: Text(conversation.muted ? l.dmUnmute : l.dmMute),
            ),
          if (widget.onToggleBlock != null)
            PopupMenuItem<String>(
              value: 'block',
              child: Text(conversation.blocked ? l.dmUnblock : l.dmBlock),
            ),
        ],
      ),
    );
  }
}

/// InboxScreen is the Inbox content pane: the open DM thread and its input.
/// With no peer selected it shows the empty state. The other Inbox kinds
/// (invites, system messages, mentions) land here later.
class InboxScreen extends StatefulWidget {
  const InboxScreen({
    super.key,
    required this.api,
    this.peer,
    this.profile,
    this.blocked = false,
    this.system = false,
    this.invite,
    this.inviteProfile,
    this.onJoinInvite,
    this.mentions = false,
    this.mentionList = const <InboxMention>[],
    this.profiles = const <String, Profile>{},
    this.onOpenMention,
    this.reloadToken = 0,
    this.onChanged,
    this.onBack,
  });

  final ConcordApi api;

  /// peer is the open conversation's peer pubkey (hex), or null for none.
  final String? peer;
  final Profile? profile;

  /// system shows the fixed system-message view (release notes) instead of a
  /// direct-message thread.
  final bool system;

  /// invite shows the invite card instead of a DM thread.
  final InboxInvite? invite;
  final Profile? inviteProfile;
  final Future<void> Function(InboxInvite invite)? onJoinInvite;

  /// mentions shows the fixed mention box (cross-community mentions).
  final bool mentions;
  final List<InboxMention> mentionList;
  final Map<String, Profile> profiles;
  final ValueChanged<InboxMention>? onOpenMention;

  /// blocked disables the composer for a blocked peer.
  final bool blocked;

  /// reloadToken changes when the shell receives a DM event for the open peer,
  /// so the thread reloads without losing its state.
  final int reloadToken;
  final VoidCallback? onChanged;
  final VoidCallback? onBack;

  @override
  State<InboxScreen> createState() => _InboxScreenState();
}

class _InboxScreenState extends State<InboxScreen> {
  final TextEditingController _controller = TextEditingController();
  final ScrollController _scroll = ScrollController();
  bool _sending = false;

  InboxRepository get _repo => ConcordData.of(widget.api).inbox;
  List<DmMessage> get _messages {
    final peer = widget.peer;
    return peer == null ? const <DmMessage>[] : _repo.threadOf(peer);
  }

  bool get _loading {
    final peer = widget.peer;
    return peer != null &&
        !_repo.hasThread(peer) &&
        _repo.isThreadLoading(peer);
  }

  @override
  void initState() {
    super.initState();
    _repo.addListener(_onRepoChanged);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && widget.peer != null) _repo.ensureThread(widget.peer!);
    });
  }

  @override
  void didUpdateWidget(covariant InboxScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    final peer = widget.peer;
    if (oldWidget.peer != peer) {
      if (peer != null) {
        _repo.ensureThread(peer);
        _scrollToEnd();
      }
    } else if (oldWidget.reloadToken != widget.reloadToken && peer != null) {
      // A live DM for the open peer refreshes silently; the repository already
      // painted the thread, so a spinner would just flash.
      _repo.refreshThread(peer);
    }
  }

  @override
  void dispose() {
    _repo.removeListener(_onRepoChanged);
    _controller.dispose();
    _scroll.dispose();
    super.dispose();
  }

  /// _onRepoChanged rebuilds from the repository and follows the newest message.
  void _onRepoChanged() {
    if (!mounted) return;
    setState(() {});
    _scrollToEnd();
  }

  Future<void> _send() async {
    final peer = widget.peer;
    final text = _controller.text.trim();
    if (peer == null || text.isEmpty || _sending) return;
    setState(() => _sending = true);
    try {
      final result = await widget.api.sendDm(peer: peer, text: text);
      if (!mounted || widget.peer != peer) return;
      _controller.clear();
      // Touch platforms drop focus so the keyboard does not cover the message.
      dismissKeyboardAfterSend();
      setState(() => _sending = false);
      _repo.appendThread(peer, result.message);
      if (result.warning.isNotEmpty) {
        final l = AppLocalizations.of(context);
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.sendFailed(result.warning))));
      }
      _scrollToEnd();
    } catch (error) {
      if (!mounted) return;
      setState(() => _sending = false);
      final l = AppLocalizations.of(context);
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.sendFailed('$error'))));
    }
  }

  void _scrollToEnd() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _scroll.hasClients) {
        _scroll.jumpTo(_scroll.position.maxScrollExtent);
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    if (widget.system) {
      return _SystemView(title: l.inboxSystem, onBack: widget.onBack);
    }
    if (widget.invite != null) {
      return _InviteView(
        invite: widget.invite!,
        fromProfile: widget.inviteProfile,
        onJoin: widget.onJoinInvite,
        onBack: widget.onBack,
      );
    }
    if (widget.mentions) {
      return _MentionsView(
        mentions: widget.mentionList,
        profiles: widget.profiles,
        onOpen: widget.onOpenMention,
        onBack: widget.onBack,
      );
    }
    final peer = widget.peer;
    if (peer == null) {
      return Center(
        key: const Key('inbox-screen'),
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 360),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(
                Icons.inbox_outlined,
                size: 56,
                color: theme.colorScheme.primary,
              ),
              const SizedBox(height: 12),
              Text(l.inbox, style: theme.textTheme.headlineSmall),
              const SizedBox(height: 4),
              Text(l.inboxEmpty, style: theme.textTheme.bodySmall),
            ],
          ),
        ),
      );
    }

    final label = authorLabel(peer, widget.profile);
    return Column(
      key: const Key('inbox-screen'),
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Row(
              children: [
                if (widget.onBack != null) ...[
                  BackButton(onPressed: widget.onBack),
                  const SizedBox(width: 4),
                ],
                UserAvatar(pubkey: peer, profile: widget.profile, radius: 14),
                const SizedBox(width: 10),
                Expanded(
                  child: Text(
                    label.name,
                    style: theme.textTheme.titleMedium,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        Expanded(
          child: _loading
              ? LoadingStatus(label: l.loadingMessages)
              : _messages.isEmpty
              ? Center(
                  child: Text(l.noMessages, style: theme.textTheme.bodySmall),
                )
              : ListView.builder(
                  controller: _scroll,
                  padding: const EdgeInsets.symmetric(vertical: 8),
                  itemCount: _messages.length,
                  itemBuilder: (context, index) =>
                      _DmBubble(message: _messages[index]),
                ),
        ),
        const Divider(height: 1),
        _composer(context, l),
      ],
    );
  }

  Widget _composer(BuildContext context, AppLocalizations l) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 8, 12, 8),
      // Field and send button share a tap region so the button does not count
      // as an outside tap; any tap elsewhere closes the keyboard.
      child: KeyboardDismissOnTapOutside(
        child: Row(
          children: [
            Expanded(
              child: TextField(
                key: const Key('inbox-input'),
                controller: _controller,
                enabled: !widget.blocked,
                minLines: 1,
                maxLines: 5,
                textInputAction: TextInputAction.send,
                onSubmitted: (_) => _send(),
                decoration: InputDecoration(
                  hintText: widget.blocked ? l.dmBlocked : l.dmMessageHint,
                  isDense: true,
                ),
              ),
            ),
            const SizedBox(width: 8),
            IconButton(
              key: const Key('inbox-send'),
              onPressed: _sending || widget.blocked ? null : _send,
              icon: _sending
                  ? const SizedBox(
                      width: 18,
                      height: 18,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.send),
            ),
          ],
        ),
      ),
    );
  }
}

/// _DmBubble is one message in a DM thread: outgoing messages align right in
/// the primary container color, incoming ones left in the surface color.
class _DmBubble extends StatelessWidget {
  const _DmBubble({required this.message});

  final DmMessage message;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final outgoing = message.outgoing;
    return Align(
      key: Key('inbox-message-${message.key}'),
      alignment: outgoing ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        margin: const EdgeInsets.symmetric(horizontal: 12, vertical: 3),
        padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
        constraints: const BoxConstraints(maxWidth: 480),
        decoration: BoxDecoration(
          color: outgoing
              ? scheme.primaryContainer
              : scheme.surfaceContainerHighest,
          borderRadius: BorderRadius.circular(12),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(message.content, style: theme.textTheme.bodyMedium),
            const SizedBox(height: 2),
            Text(
              _formatTime(context, message.time),
              style: theme.textTheme.labelSmall?.copyWith(
                color: theme.hintColor,
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// _FixedRow is a fixed Inbox row (the system-message entry): an icon, a label,
/// and the shared left-edge unread indicator, with no avatar or menu.
class _FixedRow extends StatefulWidget {
  const _FixedRow({
    required this.id,
    required this.icon,
    required this.label,
    required this.selected,
    required this.unread,
    required this.onTap,
  });

  final String id;
  final IconData icon;
  final String label;
  final bool selected;
  final bool unread;
  final VoidCallback onTap;

  @override
  State<_FixedRow> createState() => _FixedRowState();
}

class _FixedRowState extends State<_FixedRow> {
  bool _hovered = false;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return MouseRegion(
      onEnter: (_) => setState(() => _hovered = true),
      onExit: (_) => setState(() => _hovered = false),
      child: InkWell(
        key: Key('inbox-row-${widget.id}'),
        onTap: widget.onTap,
        child: SizedBox(
          height: 48,
          child: Row(
            children: [
              UnreadIndicator(
                id: widget.id,
                prefix: 'inbox',
                selected: widget.selected,
                unread: widget.unread,
                hovered: _hovered,
              ),
              Expanded(
                child: Padding(
                  padding: const EdgeInsetsDirectional.fromSTEB(8, 0, 12, 0),
                  child: Row(
                    children: [
                      Icon(widget.icon, size: 20),
                      const SizedBox(width: 12),
                      Expanded(
                        child: Text(
                          widget.label,
                          style: theme.textTheme.bodyMedium?.copyWith(
                            fontWeight: widget.unread
                                ? FontWeight.bold
                                : FontWeight.normal,
                          ),
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// _InviteRow is one received-invite row: sender label, an invite preview, the
/// time, and the shared unread indicator (unhandled).
class _InviteRow extends StatefulWidget {
  const _InviteRow({
    required this.invite,
    required this.profiles,
    required this.selected,
    required this.onTap,
  });

  final InboxInvite invite;
  final Map<String, Profile> profiles;
  final bool selected;
  final VoidCallback? onTap;

  @override
  State<_InviteRow> createState() => _InviteRowState();
}

class _InviteRowState extends State<_InviteRow> {
  bool _hovered = false;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final invite = widget.invite;
    final label = invite.from.isEmpty
        ? l.inviteLink
        : authorLabel(invite.from, widget.profiles[invite.from]).name;
    final unread = !invite.handled;
    return MouseRegion(
      onEnter: (_) => setState(() => _hovered = true),
      onExit: (_) => setState(() => _hovered = false),
      child: InkWell(
        key: Key('inbox-invite-${invite.id}'),
        onTap: widget.onTap,
        child: SizedBox(
          height: 56,
          child: Row(
            children: [
              UnreadIndicator(
                id: invite.id,
                prefix: 'inbox',
                selected: widget.selected,
                unread: unread,
                hovered: _hovered,
              ),
              Expanded(
                child: Padding(
                  padding: const EdgeInsetsDirectional.fromSTEB(8, 0, 12, 0),
                  child: Row(
                    children: [
                      const Icon(Icons.mail_outline, size: 20),
                      const SizedBox(width: 12),
                      Expanded(
                        child: Column(
                          mainAxisAlignment: MainAxisAlignment.center,
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              label,
                              style: theme.textTheme.bodyMedium?.copyWith(
                                fontWeight: unread
                                    ? FontWeight.bold
                                    : FontWeight.normal,
                              ),
                              overflow: TextOverflow.ellipsis,
                            ),
                            Text(
                              l.inviteLink,
                              style: theme.textTheme.bodySmall?.copyWith(
                                color: theme.hintColor,
                              ),
                              overflow: TextOverflow.ellipsis,
                            ),
                          ],
                        ),
                      ),
                      if (invite.at > 0) ...[
                        const SizedBox(width: 8),
                        Text(
                          _formatTime(context, invite.time),
                          style: theme.textTheme.labelSmall?.copyWith(
                            color: theme.hintColor,
                          ),
                        ),
                      ],
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// _InviteView is the Inbox invite content: the invite card and a Join button.
class _InviteView extends StatelessWidget {
  const _InviteView({
    required this.invite,
    this.fromProfile,
    this.onJoin,
    this.onBack,
  });

  final InboxInvite invite;
  final Profile? fromProfile;
  final Future<void> Function(InboxInvite invite)? onJoin;
  final VoidCallback? onBack;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final label = invite.from.isEmpty
        ? l.inviteLink
        : authorLabel(invite.from, fromProfile).name;
    return Column(
      key: const Key('inbox-invite-view'),
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Row(
              children: [
                if (onBack != null) ...[
                  BackButton(onPressed: onBack),
                  const SizedBox(width: 4),
                ],
                Expanded(
                  child: Text(
                    l.inviteLink,
                    style: theme.textTheme.titleMedium,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        Expanded(
          child: Center(
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 420),
              child: Card(
                child: Padding(
                  padding: const EdgeInsets.all(20),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        Icons.mail_outline,
                        size: 48,
                        color: theme.colorScheme.primary,
                      ),
                      const SizedBox(height: 12),
                      Text(l.inviteLink, style: theme.textTheme.titleMedium),
                      const SizedBox(height: 6),
                      Text(label, style: theme.textTheme.bodySmall),
                      const SizedBox(height: 16),
                      FilledButton.icon(
                        key: const Key('inbox-invite-join'),
                        onPressed: onJoin == null
                            ? null
                            : () => onJoin!(invite),
                        icon: const Icon(Icons.login, size: 18),
                        label: Text(l.join),
                      ),
                    ],
                  ),
                ),
              ),
            ),
          ),
        ),
      ],
    );
  }
}

/// _MentionsView is the readonly mention box: every recent message that
/// mentions the account, across communities. Tapping one jumps to it.
class _MentionsView extends StatelessWidget {
  const _MentionsView({
    required this.mentions,
    required this.profiles,
    this.onOpen,
    this.onBack,
  });

  final List<InboxMention> mentions;
  final Map<String, Profile> profiles;
  final ValueChanged<InboxMention>? onOpen;
  final VoidCallback? onBack;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Column(
      key: const Key('inbox-mentions'),
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Row(
              children: [
                if (onBack != null) ...[
                  BackButton(onPressed: onBack),
                  const SizedBox(width: 4),
                ],
                Expanded(
                  child: Text(
                    l.inboxMentions,
                    style: theme.textTheme.titleMedium,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        Expanded(
          child: mentions.isEmpty
              ? Center(
                  child: Text(l.inboxEmpty, style: theme.textTheme.bodySmall),
                )
              : ListView.builder(
                  padding: const EdgeInsets.symmetric(vertical: 8),
                  itemCount: mentions.length,
                  itemBuilder: (context, index) {
                    final mention = mentions[index];
                    final label = authorLabel(
                      mention.author,
                      profiles[mention.author],
                    );
                    return InkWell(
                      key: Key('inbox-mention-${mention.id}'),
                      onTap: onOpen == null ? null : () => onOpen!(mention),
                      child: Padding(
                        padding: const EdgeInsetsDirectional.fromSTEB(
                          16,
                          8,
                          16,
                          8,
                        ),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Row(
                              children: [
                                Expanded(
                                  child: Text(
                                    label.name,
                                    style: theme.textTheme.bodyMedium?.copyWith(
                                      fontWeight: FontWeight.bold,
                                    ),
                                    overflow: TextOverflow.ellipsis,
                                  ),
                                ),
                                Text(
                                  _formatTime(context, mention.time),
                                  style: theme.textTheme.labelSmall?.copyWith(
                                    color: theme.hintColor,
                                  ),
                                ),
                              ],
                            ),
                            const SizedBox(height: 2),
                            Text(
                              mention.content,
                              style: theme.textTheme.bodyMedium,
                              maxLines: 3,
                              overflow: TextOverflow.ellipsis,
                            ),
                          ],
                        ),
                      ),
                    );
                  },
                ),
        ),
      ],
    );
  }
}

/// _SystemView is the readonly system-message pane: the bundled release notes,
/// plus a Reload button on Web to pick up a new deployment.
class _SystemView extends StatelessWidget {
  const _SystemView({required this.title, this.onBack});

  final String title;
  final VoidCallback? onBack;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Column(
      key: const Key('inbox-system'),
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Row(
              children: [
                if (onBack != null) ...[
                  BackButton(onPressed: onBack),
                  const SizedBox(width: 4),
                ],
                Expanded(
                  child: Text(
                    title,
                    style: theme.textTheme.titleMedium,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                if (reloadSupported())
                  TextButton.icon(
                    key: const Key('inbox-reload'),
                    onPressed: reloadPage,
                    icon: const Icon(Icons.refresh, size: 18),
                    label: Text(l.reloadApp),
                  ),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        Expanded(
          child: ListView(
            padding: const EdgeInsets.symmetric(vertical: 8),
            children: [
              for (final note in kReleaseNotes) _ReleaseCard(note: note),
            ],
          ),
        ),
      ],
    );
  }
}

/// _ReleaseCard renders one bundled release note (version, date, changes).
class _ReleaseCard extends StatelessWidget {
  const _ReleaseCard({required this.note});

  final ReleaseNote note;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Container(
      margin: const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: theme.colorScheme.surfaceContainerHighest,
        borderRadius: BorderRadius.circular(12),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Text('v${note.version}', style: theme.textTheme.titleSmall),
              const SizedBox(width: 8),
              Text(
                note.date,
                style: theme.textTheme.labelSmall?.copyWith(
                  color: theme.hintColor,
                ),
              ),
            ],
          ),
          const SizedBox(height: 6),
          for (final change in note.changes)
            Padding(
              padding: const EdgeInsets.only(bottom: 2),
              child: Text('• $change', style: theme.textTheme.bodySmall),
            ),
        ],
      ),
    );
  }
}

/// _formatTime shows the clock time for today's messages and a short date
/// otherwise.
String _formatTime(BuildContext context, DateTime time) {
  final localizations = MaterialLocalizations.of(context);
  final now = DateTime.now();
  final sameDay =
      time.year == now.year && time.month == now.month && time.day == now.day;
  if (sameDay) {
    return localizations.formatTimeOfDay(
      TimeOfDay.fromDateTime(time),
      alwaysUse24HourFormat: true,
    );
  }
  return localizations.formatShortDate(time);
}
