import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';

/// RoleColors owns every color the GUI derives for roles and their members
/// (GUI-40..43). A CORD-04 role carries its own `color` (0xRRGGBB); when that is
/// unset the role gets a stable entry from [palette], keyed by its name, so the
/// same role always resolves to the same color. Authors and communities without
/// a role use [roleless] (GUI-52). Edit [palette] to retune role colors without
/// touching protocol code.
class RoleColors {
  RoleColors._();

  /// roleless is the muted gray for anything without a role: a member's name
  /// and key-shape placeholder, and a community's icon placeholder.
  static const Color roleless = Color(0xFF9E9E9E);

  /// palette is the fixed set of accent colors assigned to roles that have no
  /// CORD-04 color. Keep it short: entries are chosen by a hash, so an equal
  /// key always resolves to the same color.
  static const List<Color> palette = <Color>[
    Color(0xFF5865F2), // blurple
    Color(0xFFEB459E), // pink
    Color(0xFF57F287), // green
    Color(0xFF00A8FC), // azure
    Color(0xFFED4245), // red
    Color(0xFF9B59B6), // purple
    Color(0xFFE67E22), // orange
    Color(0xFF1ABC9C), // teal
    Color(0xFF3BA55D), // moss
    Color(0xFFFAA61A), // amber
  ];

  /// role resolves a role's display color: the CORD-04 value when it is set,
  /// otherwise a stable palette color derived from its name (or id).
  static Color role(Role role) {
    final rgb = role.color & 0xFFFFFF;
    if (rgb != 0) return Color(0xFF000000 | rgb);
    return automatic(role.name.isNotEmpty ? role.name : role.id);
  }

  /// automatic picks the stable palette color for [key]. It is public so a
  /// preview can show the color a role would get before it is saved.
  static Color automatic(String key) => _palette(key);

  static Color _palette(String key) {
    var hash = 0;
    for (final unit in key.codeUnits) {
      hash = (hash * 31 + unit) & 0x7fffffff;
    }
    return palette[hash % palette.length];
  }
}
