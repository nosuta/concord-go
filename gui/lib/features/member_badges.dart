import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/role_colors.dart';

/// The engine's sentinel section id for the community owner.
const String ownerGroupId = 'owner';

/// highestServerRole returns the member's most senior server-scope role: the
/// one with the lowest CORD-04 position. Null when there is no server role.
Role? highestServerRole(Member member, List<Role> roles) {
  Role? best;
  for (final id in member.roleIds) {
    final role = roles.where((entry) => entry.id == id).firstOrNull;
    if (role == null || !role.scopeServer) continue;
    if (best == null || role.position < best.position) best = role;
  }
  return best;
}

/// badgeRoles lists the roles shown as badges under a member's name (GUI-40):
/// server-scope roles from most to least senior first, then channel-scope
/// roles in the same order.
List<Role> badgeRoles(Member member, List<Role> roles) {
  final held = <Role>[];
  for (final id in member.roleIds) {
    final role = roles.where((entry) => entry.id == id).firstOrNull;
    if (role != null) held.add(role);
  }
  held.sort((a, b) {
    if (a.scopeServer != b.scopeServer) return a.scopeServer ? -1 : 1;
    return a.position.compareTo(b.position);
  });
  return held;
}

/// memberNameColor is the same tint for the member list rows and the member
/// sheet: the theme's grayscale owner color, otherwise the most senior server
/// role's color, or the muted roleless color (GUI-41/52/60).
Color memberNameColor(
  BuildContext context,
  Member member,
  List<Role> roles, {
  bool? isOwner,
}) {
  if (isOwner ?? member.groupId == ownerGroupId) return AppTheme.owner(context);
  final highest = highestServerRole(member, roles);
  return highest == null ? AppTheme.members(context) : RoleColors.role(highest);
}

/// RoleBadge is a compact pill for one role under a member's name (GUI-40).
/// Its color is the role's CORD-04 color or the palette fallback.
class RoleBadge extends StatelessWidget {
  const RoleBadge({super.key, required this.role, required this.color});

  final Role role;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.18),
        borderRadius: BorderRadius.circular(8),
        border: Border.all(color: color.withValues(alpha: 0.6)),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Container(
            width: 5,
            height: 5,
            decoration: BoxDecoration(color: color, shape: BoxShape.circle),
          ),
          const SizedBox(width: 3),
          Text(
            role.name.isEmpty ? shortHex(role.id) : role.name,
            style: Theme.of(context).textTheme.labelSmall?.copyWith(
              fontSize: 10,
              color: color,
              fontWeight: FontWeight.w600,
            ),
          ),
        ],
      ),
    );
  }
}

/// BotBadge is a compact pill for authors whose kind-0 metadata sets the
/// NIP-24 "bot" flag (GUI-44), independent of CORD-04 roles.
class BotBadge extends StatelessWidget {
  const BotBadge({super.key, required this.label});

  final String label;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
      decoration: BoxDecoration(
        color: scheme.secondaryContainer,
        borderRadius: BorderRadius.circular(8),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(
            Icons.smart_toy_outlined,
            size: 10,
            color: scheme.onSecondaryContainer,
          ),
          const SizedBox(width: 3),
          Text(
            label,
            style: Theme.of(context).textTheme.labelSmall?.copyWith(
              fontSize: 10,
              color: scheme.onSecondaryContainer,
              fontWeight: FontWeight.w600,
            ),
          ),
        ],
      ),
    );
  }
}
