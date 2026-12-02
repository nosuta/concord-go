import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/role_colors.dart';

Role role({
  String id = 'r',
  String name = 'Mod',
  int color = 0,
  bool scopeServer = true,
}) => Role(
  id: id,
  name: name,
  permissions: 0,
  position: 0,
  color: color,
  scopeServer: scopeServer,
  scopeChannel: '',
);

void main() {
  test('uses the CORD-04 color when one is set', () {
    expect(RoleColors.role(role(color: 0x00ff00)), const Color(0xFF00FF00));
  });

  test('falls back to a stable palette color keyed by name', () {
    final a = RoleColors.role(role(color: 0));
    final b = RoleColors.role(role(color: 0));
    expect(a, b);
    expect(RoleColors.palette, contains(a));
    // A different name is not required to differ, but the palette is used.
    expect(
      RoleColors.palette,
      contains(RoleColors.role(role(name: 'Other', color: 0))),
    );
  });
}
