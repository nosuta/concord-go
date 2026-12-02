import 'package:concord/api/concord_api.dart';

/// CORD-04 §3 permission bits, shared by screens that hide an action the engine
/// would reject. The engine re-checks every write, so these are affordances,
/// never a security boundary.
abstract final class PermBits {
  static const int manageRoles = 1 << 0;
  static const int manageChannels = 1 << 1;
  static const int manageMetadata = 1 << 2;
  static const int kick = 1 << 3;
  static const int ban = 1 << 4;
  static const int manageMessages = 1 << 5;
  static const int createInvite = 1 << 6;
  static const int viewAuditLog = 1 << 8;
  static const int mentionEveryone = 1 << 9;
  static const int pinMessages = 1 << 11;
  static const int viewChannel = 1 << 13;
  static const int sendMessages = 1 << 14;
  static const int sendInThreads = 1 << 15;
  static const int attachFiles = 1 << 16;
  static const int addReactions = 1 << 17;
  static const int readMessageHistory = 1 << 18;
  static const int connect = 1 << 19;
  static const int speak = 1 << 20;
  static const int video = 1 << 21;
  static const int prioritySpeaker = 1 << 22;
  static const int moderateMembers = 1 << 26;
  static const int manageNicknames = 1 << 28;

  /// The control-authority union (CORD-04 §3): holding any bit here lets a
  /// member write Control editions through a staff Grant.
  static const int staff =
      manageRoles |
      manageChannels |
      manageMetadata |
      ban |
      createInvite |
      pinMessages;

  /// The member-moderation bits the member action sheet offers. Each is checked
  /// against the target's rank through AdminService.CanAct.
  static const int memberModeration =
      manageRoles | kick | ban | moderateMembers | manageNicknames;
}

extension CommunityPermissionsX on CommunityPermissions {
  /// can reports whether every bit in [bits] is held.
  bool can(int bits) => has(bits);

  /// canAny reports whether at least one bit in [bits] is held.
  bool canAny(int bits) => owner || permissions & bits != 0;

  /// isStaff reports control authority: the owner, or a holder of any
  /// CORD-04 §3 staff bit.
  bool get isStaff => canAny(PermBits.staff);
}

extension ChannelPermissionsX on Channel {
  /// canInChannel reports whether [bits] are held in this Channel (CORD-04 §8).
  /// A null mask means the caller never received engine bits (a hand-built
  /// Channel, or a legacy engine), so the UI stays permissive rather than
  /// hiding every action.
  bool canInChannel(int bits) =>
      permissions == null || permissions! & bits == bits;
}
