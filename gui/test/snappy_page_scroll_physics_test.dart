import 'dart:math' as math;

import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/features/snappy_page_scroll_physics.dart';

void main() {
  test('settles with a stiffer, critically damped spring than the default', () {
    final spring = const SnappyPageScrollPhysics().spring;
    // The default is mass 0.5, stiffness 100, ratio 1.1; this is firmer.
    expect(spring.stiffness, greaterThan(100.0));
    expect(spring.mass, 0.5);
    // ratio 1.0 => damping == 2 * sqrt(mass * stiffness).
    expect(
      spring.damping,
      closeTo(2 * math.sqrt(spring.mass * spring.stiffness), 0.01),
    );
  });

  test('applyTo keeps the type and parents to the given physics', () {
    const ancestor = ClampingScrollPhysics();
    final applied = const SnappyPageScrollPhysics().applyTo(ancestor);
    expect(applied, isA<SnappyPageScrollPhysics>());
    expect(applied.parent, same(ancestor));
  });
}
