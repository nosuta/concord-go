import 'package:flutter/foundation.dart';
import 'package:flutter/gestures.dart' show kTouchSlop;
import 'package:material_ui/material_ui.dart';

/// isPointerKeyboardPlatform reports whether the platform's primary input is a
/// keyboard/pointer (Web, macOS, Windows, Linux) rather than touch (iOS,
/// Android, Fuchsia). Web and desktop reveal menus on hover (GUI-31) and use
/// Enter-to-send instead of an on-screen send button (GUI-55); touch platforms
/// use tap/long-press and an on-screen action instead.
bool isPointerKeyboardPlatform() {
  if (kIsWeb) return true;
  switch (defaultTargetPlatform) {
    case TargetPlatform.macOS:
    case TargetPlatform.windows:
    case TargetPlatform.linux:
      return true;
    case TargetPlatform.android:
    case TargetPlatform.iOS:
    case TargetPlatform.fuchsia:
      return false;
  }
}

/// revealMenusOnHover reports whether row overflow menus should appear on
/// pointer hover. Web and desktop reveal on hover; touch platforms use
/// tap/long-press instead (GUI-31).
bool revealMenusOnHover() => isPointerKeyboardPlatform();

/// dismissKeyboardAfterSend closes the on-screen keyboard and drops focus after
/// a message is posted on touch platforms (iOS/Android/Fuchsia), so the message
/// the user just sent is not hidden behind the keyboard. Web and desktop keep
/// focus so Enter-to-send stays fast for continuous typing.
void dismissKeyboardAfterSend() {
  if (isPointerKeyboardPlatform()) return;
  FocusManager.instance.primaryFocus?.unfocus();
}

/// KeyboardDismissOnTapOutside closes the on-screen keyboard when the user
/// taps outside [child] (a text field and its surrounding composer controls).
/// Flutter's default only unfocuses on pointer/keyboard platforms, which left
/// the composer focused and the keyboard up on Android/iOS when tapping the
/// timeline. The dismissal waits for a tap-up near where the pointer went down,
/// so dragging to scroll the message list (which also starts with a pointer
/// down) does not close the keyboard.
///
/// Wrap the whole composer so buttons beside the field are not "outside".
class KeyboardDismissOnTapOutside extends StatefulWidget {
  const KeyboardDismissOnTapOutside({super.key, required this.child});

  final Widget child;

  @override
  State<KeyboardDismissOnTapOutside> createState() =>
      _KeyboardDismissOnTapOutsideState();
}

class _KeyboardDismissOnTapOutsideState
    extends State<KeyboardDismissOnTapOutside> {
  Offset? _down;

  void _onTapOutside(PointerDownEvent event) => _down = event.position;

  void _onTapUpOutside(PointerUpEvent event) {
    final down = _down;
    _down = null;
    // A drag (scrolling, selecting text) is not a tap: leave the keyboard up.
    if (down == null || (event.position - down).distance > kTouchSlop) return;
    FocusManager.instance.primaryFocus?.unfocus();
  }

  @override
  Widget build(BuildContext context) {
    return TextFieldTapRegion(
      onTapInside: (_) => _down = null,
      onTapOutside: _onTapOutside,
      onTapUpOutside: _onTapUpOutside,
      child: widget.child,
    );
  }
}

/// HoverBuilder tracks whether the pointer is inside it and hands that to
/// [builder], so a whole row can reveal its overflow menu on hover rather than
/// only when the (invisible) trigger itself is hovered. On touch platforms
/// [builder] always receives false and the row offers the actions on
/// tap/long-press instead (GUI-31).
class HoverBuilder extends StatefulWidget {
  const HoverBuilder({super.key, required this.builder});

  final Widget Function(BuildContext context, bool hovering) builder;

  @override
  State<HoverBuilder> createState() => _HoverBuilderState();
}

class _HoverBuilderState extends State<HoverBuilder> {
  bool _hovering = false;

  @override
  Widget build(BuildContext context) {
    return MouseRegion(
      onEnter: (_) => setState(() => _hovering = true),
      onExit: (_) => setState(() => _hovering = false),
      child: widget.builder(context, _hovering && revealMenusOnHover()),
    );
  }
}

/// HoverReveal wraps a row's overflow trigger: it fades in when [visible] and
/// blocks pointer events while hidden, keeping the layout slot reserved so the
/// row does not jump.
class HoverReveal extends StatelessWidget {
  const HoverReveal({super.key, required this.visible, required this.child});

  final bool visible;
  final Widget child;

  @override
  Widget build(BuildContext context) {
    return AnimatedOpacity(
      opacity: visible ? 1 : 0,
      duration: const Duration(milliseconds: 100),
      child: IgnorePointer(ignoring: !visible, child: child),
    );
  }
}
