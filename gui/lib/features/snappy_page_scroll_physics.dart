import 'package:flutter/widgets.dart';

/// SnappyPageScrollPhysics makes a [PageView] settle onto its pages more
/// firmly on touch. The default page physics uses the platform spring
/// (`ScrollPhysics._kDefaultSpring`: mass 0.5, stiffness 100, ratio 1.1), which
/// on iOS feels loose; here the page is pulled onto the boundary with a stiffer,
/// critically damped spring, so the swipe "sticks" to a page instead of
/// lingering between two.
///
/// Pass it as a PageView's `physics`. The PageView wraps it with its own
/// page-snapping physics and delegates `spring`/`toleranceFor` to it, so only
/// the settle changes — the snapping rule and the finger-following drag are
/// untouched.
class SnappyPageScrollPhysics extends PageScrollPhysics {
  const SnappyPageScrollPhysics({super.parent});

  @override
  SnappyPageScrollPhysics applyTo(ScrollPhysics? ancestor) {
    return SnappyPageScrollPhysics(parent: buildParent(ancestor));
  }

  // Roughly four times the default stiffness (a noticeably quicker snap) and
  // critically damped (ratio 1.0) so it locks in without overshooting.
  @override
  SpringDescription get spring => SpringDescription.withDampingRatio(
    mass: 0.5,
    stiffness: 400.0,
    ratio: 1.0,
  );
}
