import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/permissions.dart';

void main() {
  group('CommunityPermissions', () {
    test('owner can do anything', () {
      const perms = CommunityPermissions(permissions: 0, owner: true);
      expect(perms.can(PermBits.manageRoles), isTrue);
      expect(perms.canAny(PermBits.staff), isTrue);
      expect(perms.isStaff, isTrue);
    });

    test('staff requires one of the control bits', () {
      const manager = CommunityPermissions(
        permissions: PermBits.manageRoles,
        owner: false,
      );
      expect(manager.isStaff, isTrue);

      // KICK alone is a moderation action but not control authority.
      const moderator = CommunityPermissions(
        permissions: PermBits.kick,
        owner: false,
      );
      expect(moderator.isStaff, isFalse);
      expect(moderator.can(PermBits.kick), isTrue);
    });

    test('can requires every requested bit', () {
      const perms = CommunityPermissions(
        permissions: PermBits.sendMessages | PermBits.attachFiles,
        owner: false,
      );
      expect(perms.can(PermBits.sendMessages), isTrue);
      expect(
        perms.can(PermBits.sendMessages | PermBits.addReactions),
        isFalse,
      );
    });
  });

  group('Channel permissions', () {
    const channel = Channel(
      id: 'c',
      name: 'general',
      private: false,
      epoch: 0,
      permissions: PermBits.sendMessages,
    );

    test('grants only the bits the engine returned', () {
      expect(channel.canInChannel(PermBits.sendMessages), isTrue);
      expect(channel.canInChannel(PermBits.addReactions), isFalse);
    });

    test('a missing mask stays permissive for hand-built channels', () {
      const legacy = Channel(id: 'c', name: 'general', private: false, epoch: 0);
      expect(legacy.permissions, isNull);
      expect(legacy.canInChannel(PermBits.sendMessages), isTrue);
    });
  });
}
