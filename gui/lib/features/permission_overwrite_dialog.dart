import 'package:material_ui/material_ui.dart';

import 'package:concord/l10n/app_localizations.dart';

/// channelPermissionGroups lists the CORD-04 §3 channel bits an overwrite may
/// carry (the engine masks writes to OverwriteMask on decode). MANAGE_MESSAGES
/// is the one legacy bit the mask includes.
const Map<String, List<({String name, int bit})>> channelPermissionGroups =
    <String, List<({String name, int bit})>>{
      'general': <({String name, int bit})>[
        (name: 'manage-messages', bit: 1 << 5),
        (name: 'view-channel', bit: 1 << 13),
      ],
      'text': <({String name, int bit})>[
        (name: 'send-messages', bit: 1 << 14),
        (name: 'send-in-threads', bit: 1 << 15),
        (name: 'attach-files', bit: 1 << 16),
        (name: 'add-reactions', bit: 1 << 17),
        (name: 'read-message-history', bit: 1 << 18),
      ],
      'voice': <({String name, int bit})>[
        (name: 'connect', bit: 1 << 19),
        (name: 'speak', bit: 1 << 20),
        (name: 'video', bit: 1 << 21),
        (name: 'priority-speaker', bit: 1 << 22),
        (name: 'mute-members', bit: 1 << 23),
        (name: 'deafen-members', bit: 1 << 24),
        (name: 'move-members', bit: 1 << 25),
        (name: 'moderate-members', bit: 1 << 26),
      ],
    };

/// overwriteBitCount counts the set bits in an allow/deny mask for summaries.
int overwriteBitCount(int bits) {
  var count = 0;
  for (var value = bits; value != 0; value &= value - 1) {
    count++;
  }
  return count;
}

/// PermissionOverwriteResult is the allow/deny pair computed by the editor.
/// Zero/zero means the override is cleared.
class PermissionOverwriteResult {
  const PermissionOverwriteResult(this.allow, this.deny);

  final int allow;
  final int deny;
}

/// showPermissionOverwriteDialog edits one target's allow/deny bits. It is
/// shared by the channel-centric and role-centric permission screens.
Future<PermissionOverwriteResult?> showPermissionOverwriteDialog(
  BuildContext context, {
  required String title,
  int allow = 0,
  int deny = 0,
  Color? color,
}) {
  return showDialog<PermissionOverwriteResult>(
    context: context,
    builder: (_) =>
        _OverwriteDialog(title: title, allow: allow, deny: deny, color: color),
  );
}

enum _OverwriteChoice { inherit, allow, deny }

class _OverwriteDialog extends StatefulWidget {
  const _OverwriteDialog({
    required this.title,
    required this.allow,
    required this.deny,
    this.color,
  });

  final String title;
  final int allow;
  final int deny;
  final Color? color;

  @override
  State<_OverwriteDialog> createState() => _OverwriteDialogState();
}

class _OverwriteDialogState extends State<_OverwriteDialog> {
  final Map<int, _OverwriteChoice> _choices = <int, _OverwriteChoice>{};

  @override
  void initState() {
    super.initState();
    for (final group in channelPermissionGroups.values) {
      for (final permission in group) {
        final bit = permission.bit;
        _choices[bit] = widget.allow & bit != 0
            ? _OverwriteChoice.allow
            : widget.deny & bit != 0
            ? _OverwriteChoice.deny
            : _OverwriteChoice.inherit;
      }
    }
  }

  int _valueFor(_OverwriteChoice choice) {
    var value = 0;
    _choices.forEach((bit, selected) {
      if (selected == choice) value |= bit;
    });
    return value;
  }

  void _clear() {
    setState(() {
      for (final bit in _choices.keys) {
        _choices[bit] = _OverwriteChoice.inherit;
      }
    });
  }

  String _groupLabel(AppLocalizations l, String group) {
    switch (group) {
      case 'general':
        return l.permGroupGeneral;
      case 'text':
        return l.permGroupText;
      case 'voice':
        return l.permGroupVoice;
      default:
        return group;
    }
  }

  Widget _choiceButton(
    String name,
    int bit,
    _OverwriteChoice choice,
    IconData icon,
    String tooltip,
    Color active,
  ) {
    final selected = _choices[bit] == choice;
    final scheme = Theme.of(context).colorScheme;
    return IconButton(
      key: Key('overwrite-$name-${choice.name}'),
      tooltip: tooltip,
      isSelected: selected,
      style: IconButton.styleFrom(
        backgroundColor: selected
            ? active.withValues(alpha: 0.16)
            : Colors.transparent,
        foregroundColor: selected ? active : scheme.onSurfaceVariant,
      ),
      icon: Icon(icon, size: 18),
      onPressed: () => setState(() => _choices[bit] = choice),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    return AlertDialog(
      title: Row(
        children: [
          if (widget.color != null) ...[
            Container(
              width: 10,
              height: 10,
              decoration: BoxDecoration(
                color: widget.color,
                shape: BoxShape.circle,
              ),
            ),
            const SizedBox(width: 8),
          ],
          Expanded(child: Text(widget.title)),
        ],
      ),
      content: SizedBox(
        width: 460,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Text(
                l.channelPermissionsHint,
                style: theme.textTheme.bodySmall?.copyWith(
                  color: scheme.onSurfaceVariant,
                ),
              ),
              for (final group in channelPermissionGroups.entries) ...[
                Padding(
                  padding: const EdgeInsets.only(top: 12, bottom: 2),
                  child: Text(
                    _groupLabel(l, group.key),
                    style: theme.textTheme.labelMedium?.copyWith(
                      color: scheme.onSurfaceVariant,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                ),
                for (final permission in group.value)
                  Padding(
                    padding: const EdgeInsets.symmetric(vertical: 2),
                    child: Row(
                      children: [
                        Expanded(child: Text(_label(l, permission.name))),
                        _choiceButton(
                          permission.name,
                          permission.bit,
                          _OverwriteChoice.deny,
                          Icons.block,
                          l.overwriteDeny,
                          scheme.error,
                        ),
                        _choiceButton(
                          permission.name,
                          permission.bit,
                          _OverwriteChoice.inherit,
                          Icons.remove,
                          l.overwriteInherit,
                          scheme.onSurfaceVariant,
                        ),
                        _choiceButton(
                          permission.name,
                          permission.bit,
                          _OverwriteChoice.allow,
                          Icons.check,
                          l.overwriteAllow,
                          scheme.primary,
                        ),
                      ],
                    ),
                  ),
              ],
            ],
          ),
        ),
      ),
      actions: [
        TextButton(
          key: const Key('overwrite-clear'),
          onPressed: _clear,
          child: Text(l.overwriteClear),
        ),
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(l.cancel),
        ),
        FilledButton(
          key: const Key('overwrite-save'),
          onPressed: () => Navigator.of(context).pop(
            PermissionOverwriteResult(
              _valueFor(_OverwriteChoice.allow),
              _valueFor(_OverwriteChoice.deny),
            ),
          ),
          child: Text(l.save),
        ),
      ],
    );
  }
}

/// _label maps a channel permission name to its localized label.
String _label(AppLocalizations l, String name) {
  switch (name) {
    case 'manage-messages':
      return l.permManageMessages;
    case 'view-channel':
      return l.permViewChannel;
    case 'send-messages':
      return l.permSendMessages;
    case 'send-in-threads':
      return l.permSendInThreads;
    case 'attach-files':
      return l.permAttachFiles;
    case 'add-reactions':
      return l.permAddReactions;
    case 'read-message-history':
      return l.permReadMessageHistory;
    case 'connect':
      return l.permConnectVoice;
    case 'speak':
      return l.permSpeak;
    case 'video':
      return l.permVideo;
    case 'priority-speaker':
      return l.permPrioritySpeaker;
    case 'mute-members':
      return l.permMuteMembers;
    case 'deafen-members':
      return l.permDeafenMembers;
    case 'move-members':
      return l.permMoveMembers;
    case 'moderate-members':
      return l.permModerateMembers;
    default:
      return name;
  }
}
