import 'dart:async';
import 'dart:typed_data';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/pb/event.pb.dart';

/// FakeConcordApi is an in-memory ConcordApi for widget tests. It only
/// overrides what a screen calls; the lazy godash clients in the base class
/// are never constructed, so no Bridge is required.
class FakeConcordApi extends ConcordApi {
  FakeConcordApi({super.relays}) {
    // Keep followed threads in memory without the engine RPC.
    persistThreadSubscriptions = false;
  }

  final StreamController<Event> events = StreamController<Event>.broadcast();
  final StreamController<Presence> presenceEvents =
      StreamController<Presence>.broadcast();

  List<Community> communities = <Community>[];

  /// communitiesPending makes listCommunities report that the engine is still
  /// fetching the Community List, so an empty [communities] is not yet a
  /// confirmed empty account.
  bool communitiesPending = false;
  Map<String, List<Channel>> channelsByCommunity = <String, List<Channel>>{};
  // categoriesByCommunity is inherited from ConcordApi; the fake fills it
  // directly so listChannels needs no engine round-trip.
  final List<String> createdCategories = <String>[];
  final List<String> deletedCategories = <String>[];
  final List<String> movedCategories = <String>[];
  final List<String> categoryAssignments = <String>[];
  Map<String, List<Message>> historyByChannel = <String, List<Message>>{};
  Map<String, List<CallParticipant>> participantsByChannel =
      <String, List<CallParticipant>>{};
  Map<String, String> rooms = <String, String>{};
  Map<String, List<Member>> membersByCommunity = <String, List<Member>>{};
  List<Role> roleList = <Role>[];
  final Map<String, List<ChannelOverwrite>> overwritesByChannel =
      <String, List<ChannelOverwrite>>{};
  final List<(String, String, String, String, int, int)> savedOverwrites =
      <(String, String, String, String, int, int)>[];
  final Map<String, String> syncsByChannel = <String, String>{};
  // Defaults to owner so existing widget tests see staff controls enabled.
  CommunityPermissions permissionsResult = const CommunityPermissions(
    permissions: 0,
    owner: true,
  );
  List<String> bans = <String>[];
  Map<String, Profile> profilesByPubkey = <String, Profile>{};

  /// mediaByUrl backs CommunityMediaCache: a pointer URL resolves to its bytes,
  /// or null when the URL is absent (a miss).
  Map<String, Uint8List> mediaByUrl = <String, Uint8List>{};
  final List<String> mediaRequests = <String>[];

  /// pinsByChannel backs the CORD-04 §7 Pin List; pin/unpin mutate it so a
  /// widget test can round-trip.
  Map<String, List<PinnedMessage>> pinsByChannel =
      <String, List<PinnedMessage>>{};
  final List<String> pinnedMessages = <String>[];
  final List<String> unpinnedMessages = <String>[];

  SyncStatus syncStatus = const SyncStatus(
    droppedEvents: 0,
    running: <String, bool>{},
    relays: <RelayState>[
      RelayState(url: 'wss://fake.example', connected: true),
    ],
  );

  /// Records the `full` flag of each syncCommunity call, so a test can prove the
  /// dropped-event badge takes the explicit all-channels pass.
  final List<bool> syncFullCalls = <bool>[];
  Message? nextSend;
  final List<String> sent = <String>[];

  /// The NIP-C7 quote target of each sendMessage call, paralleling [sent];
  /// empty strings for a plain send.
  final List<String> sentQuoteIds = <String>[];
  final List<String> sentQuoteAuthors = <String>[];
  final List<List<String>> sentRoleMentions = <List<String>>[];
  final List<String> joinedCalls = <String>[];
  final List<String> leftCalls = <String>[];
  final List<String> leftCommunities = <String>[];
  final List<(String, String, String)> sentDirectives = <(String, String, String)>[];
  final List<String> securityCalls = <String>[];
  List<WriterEntry> writersForChannel = const <WriterEntry>[];
  List<HeldPost> heldPostsForChannel = const <HeldPost>[];
  final List<String> deletedAccounts = <String>[];
  final List<String> loggedOutAccounts = <String>[];
  int reconnectCalls = 0;
  int listChannelsCalls = 0;
  int listCommunitiesCalls = 0;
  int listMembersCalls = 0;
  int historyCalls = 0;
  String exportSecretValue = 'nsec1faketestsecret';
  String exportNpubValue = 'npub1fakeprofileshare';
  String inviteLink = 'https://example.com/invite/abc#fragment';
  final List<String> createdInvites = <String>[];
  final List<(String, String)> revokedInvites = <(String, String)>[];

  final List<String> joinedLinks = <String>[];
  final List<String> createdCommunities = <String>[];
  final List<List<String>> createdCommunityRelays = <List<String>>[];

  /// joinedCommunityId/Name shape the Community returned by [joinLink]. When
  /// [joinAddsCommunity] is set, the joined community is also appended to
  /// [communities] so the shell sees the membership after a reload, like the
  /// engine does.
  String joinedCommunityId = 'joined';
  String joinedCommunityName = 'Joined';
  bool joinAddsCommunity = false;

  @override
  Future<Community> joinLink(String link) async {
    joinedLinks.add(link);
    final joined = Community(
      id: joinedCommunityId,
      account: activeAccount,
      name: joinedCommunityName,
      description: '',
      relays: const <String>[],
      messageExpiration: 0,
      owner: activeAccount,
    );
    if (joinAddsCommunity &&
        !communities.any((entry) => entry.id == joined.id)) {
      communities = <Community>[...communities, joined];
    }
    return joined;
  }

  @override
  Future<Community> createCommunity({
    required String name,
    List<String> relays = const <String>[],
    bool publishGenesis = true,
  }) async {
    createdCommunities.add(name);
    createdCommunityRelays.add(relays);
    final community = Community(
      id: 'created-$name',
      account: activeAccount,
      name: name,
      description: '',
      relays: relays,
      messageExpiration: 0,
      owner: activeAccount,
    );
    communities = <Community>[...communities, community];
    return community;
  }

  @override
  Future<AppSettings> setSettings({
    required List<String> relays,
    List<String> inboxRelays = const <String>[],
    List<String> dmRelays = const <String>[],
    required String theme,
    String locale = 'system',
    String broker = '',
    List<String> blossomServers = const <String>[],
    String inviteLinkBase = '',
  }) async {
    savedSettings = AppSettings(
      relays: relays,
      inboxRelays: inboxRelays,
      dmRelays: dmRelays,
      theme: theme,
      locale: locale,
      broker: broker,
      blossomServers: blossomServers,
      inviteLinkBase: inviteLinkBase,
    );
    settings = savedSettings!;
    return settings;
  }

  /// savedSettings is the last [setSettings] call, for assertions.
  AppSettings? savedSettings;

  /// getSettingsCalls counts each refresh from the engine, so a test can assert
  /// the settings screen re-reads persisted settings on open.
  int getSettingsCalls = 0;

  /// getSettingsResult, when set, is what [getSettings] returns instead of the
  /// cached [settings], so a test can simulate a background relay-list sync that
  /// changed the persisted settings after the startup snapshot.
  AppSettings? getSettingsResult;

  @override
  Future<AppSettings> getSettings() async {
    getSettingsCalls++;
    return getSettingsResult ?? settings;
  }

  /// generatedIdentities counts each [generateIdentity] call, and its return
  /// value is a deterministic pubkey.
  int generateIdentityCalls = 0;

  @override
  Future<String> generateIdentity() async {
    generateIdentityCalls++;
    final pubkey = 'generated-$generateIdentityCalls';
    accounts = <String>[...accounts, pubkey];
    activeAccount = pubkey;
    return pubkey;
  }

  @override
  Future<String> exportSecret(String pubkey) async => exportSecretValue;

  @override
  Future<String> exportNpub(String pubkey) async => exportNpubValue;

  /// loggedInBunkers records each bunker:// URI passed to [loginBunker].
  final List<String> loggedInBunkers = <String>[];

  @override
  Future<String> loginBunker(String uri) async {
    loggedInBunkers.add(uri);
    final pubkey = 'bunker-${loggedInBunkers.length}';
    accounts = <String>[...accounts, pubkey];
    activeAccount = pubkey;
    return pubkey;
  }

  /// importedSecrets records each secret passed to [importSecret].
  final List<String> importedSecrets = <String>[];

  @override
  Future<String> importSecret(String secret) async {
    importedSecrets.add(secret);
    final pubkey = 'imported-${importedSecrets.length}';
    accounts = <String>[...accounts, pubkey];
    activeAccount = pubkey;
    return pubkey;
  }

  /// loggedInNip07 records each pubkey passed to [loginNip07].
  final List<String> loggedInNip07 = <String>[];

  @override
  Future<String> loginNip07(String pubkey) async {
    loggedInNip07.add(pubkey);
    accounts = <String>[...accounts, pubkey];
    activeAccount = pubkey;
    return pubkey;
  }

  @override
  Future<Invite> createInvite({
    required String community,
    String label = '',
  }) async {
    createdInvites.add(community);
    return Invite(
      link: inviteLink,
      locator: 'locator',
      fragment: 'fragment',
      signer: 'signer',
    );
  }

  @override
  Future<void> revokeInvite({
    required String community,
    required String signer,
  }) async {
    revokedInvites.add((community, signer));
  }

  @override
  Future<void> deleteAccount(String pubkey) async {
    deletedAccounts.add(pubkey);
    accounts = accounts.where((account) => account != pubkey).toList();
    if (activeAccount == pubkey) {
      activeAccount = accounts.isEmpty ? '' : accounts.first;
    }
  }

  @override
  Future<void> logoutAccount(String pubkey) async {
    loggedOutAccounts.add(pubkey);
    accounts = accounts.where((account) => account != pubkey).toList();
    if (activeAccount == pubkey) {
      activeAccount = accounts.isEmpty ? '' : accounts.first;
    }
  }

  @override
  Stream<Event> subscribe({String community = ''}) => events.stream;

  @override
  Future<void> reconnect() async {
    reconnectCalls++;
  }

  @override
  Future<CommunityRail> listCommunities() async {
    listCommunitiesCalls++;
    return CommunityRail(communities: communities, pending: communitiesPending);
  }

  @override
  Future<void> leaveCommunity(String community) async {
    leftCommunities.add(community);
    communities = communities.where((entry) => entry.id != community).toList();
  }

  /// movedCommunities records each rail reorder request's community id.
  final List<String> movedCommunities = <String>[];

  @override
  Future<void> moveCommunity({
    required String community,
    String before = '',
    String after = '',
  }) async {
    movedCommunities.add(community);
    final from = communities.indexWhere((entry) => entry.id == community);
    if (from < 0) return;
    final moved = communities.removeAt(from);
    var to = communities.length;
    if (after.isNotEmpty) {
      final i = communities.indexWhere((entry) => entry.id == after);
      if (i >= 0) to = i;
    } else if (before.isNotEmpty) {
      final i = communities.indexWhere((entry) => entry.id == before);
      if (i >= 0) to = i + 1;
    }
    communities.insert(to.clamp(0, communities.length), moved);
  }

  @override
  Future<List<Channel>> listChannels(String community) async {
    listChannelsCalls++;
    return channelsByCommunity[community] ?? const <Channel>[];
  }

  @override
  List<Category> categoriesFor(String community) =>
      List<Category>.unmodifiable(
        categoriesByCommunity[community] ?? const <Category>[],
      );

  @override
  Future<Category> upsertCategory({
    required String community,
    String id = '',
    required String name,
  }) async {
    final list = categoriesByCommunity.putIfAbsent(
      community,
      () => <Category>[],
    );
    if (id.isEmpty) {
      final created = Category(id: 'category-$name', name: name);
      createdCategories.add(name);
      list.add(created);
      return created;
    }
    final index = list.indexWhere((c) => c.id == id);
    if (index < 0) throw StateError('unknown category $id');
    final updated = Category(id: id, name: name, position: list[index].position);
    list[index] = updated;
    return updated;
  }

  @override
  Future<void> deleteCategory({
    required String community,
    required String category,
  }) async {
    deletedCategories.add(category);
    categoriesByCommunity[community]?.removeWhere((c) => c.id == category);
  }

  @override
  Future<void> moveCategory({
    required String community,
    required String category,
    String before = '',
    String after = '',
  }) async {
    movedCategories.add('$community/$category');
    final list = categoriesByCommunity[community];
    if (list == null) return;
    final from = list.indexWhere((c) => c.id == category);
    if (from < 0) return;
    final moved = list.removeAt(from);
    var to = list.length;
    if (after.isNotEmpty) {
      final i = list.indexWhere((c) => c.id == after);
      if (i >= 0) to = i;
    } else if (before.isNotEmpty) {
      final i = list.indexWhere((c) => c.id == before);
      if (i >= 0) to = i + 1;
    }
    list.insert(to.clamp(0, list.length), moved);
  }

  @override
  Future<void> setChannelCategory({
    required String community,
    required String channel,
    String category = '',
  }) async {
    categoryAssignments.add('$channel:$category');
    final list = channelsByCommunity[community];
    if (list == null) return;
    final index = list.indexWhere((c) => c.id == channel);
    if (index < 0) return;
    final old = list[index];
    list[index] = Channel(
      id: old.id,
      name: old.name,
      private: old.private,
      epoch: old.epoch,
      lastMessageAt: old.lastMessageAt,
      voiceParticipants: old.voiceParticipants,
      order: old.order,
      view: old.view,
      category: category,
    );
  }

  @override
  Future<Channel> createChannel({
    required String community,
    required String name,
    bool private = false,
    String view = '',
    String category = '',
  }) async {
    final channel = Channel(
      id: 'channel-$name',
      name: name,
      private: private,
      epoch: 0,
      view: view.isEmpty ? 'chat' : view,
      category: category,
    );
    (channelsByCommunity[community] ??= <Channel>[]).add(channel);
    return channel;
  }

  @override
  Future<Channel> updateChannel({
    required String community,
    required String channel,
    required String name,
    required bool private,
    String view = '',
    String? category,
  }) async {
    final list = channelsByCommunity[community];
    if (list == null) throw StateError('unknown community $community');
    final index = list.indexWhere((c) => c.id == channel);
    if (index < 0) throw StateError('unknown channel $channel');
    final old = list[index];
    if (category != null) {
      // Mirrors ChannelService.Update's category_set path in the engine.
      categoryAssignments.add('$channel:$category');
    }
    final updated = Channel(
      id: old.id,
      name: name,
      private: private,
      epoch: old.epoch,
      lastMessageAt: old.lastMessageAt,
      voiceParticipants: old.voiceParticipants,
      order: old.order,
      view: view.isEmpty ? old.view : view,
      category: category ?? old.category,
    );
    list[index] = updated;
    return updated;
  }

  /// movedChannels records each reorder request as "community/channel".
  final List<String> movedChannels = <String>[];

  @override
  Future<void> moveChannel({
    required String community,
    required String channel,
    String before = '',
    String after = '',
  }) async {
    movedChannels.add('$community/$channel');
    final list = channelsByCommunity[community];
    if (list == null) return;
    final from = list.indexWhere((c) => c.id == channel);
    if (from < 0) return;
    final moved = list.removeAt(from);
    var to = list.length;
    if (after.isNotEmpty) {
      final i = list.indexWhere((c) => c.id == after);
      if (i >= 0) to = i;
    } else if (before.isNotEmpty) {
      final i = list.indexWhere((c) => c.id == before);
      if (i >= 0) to = i + 1;
    }
    list.insert(to.clamp(0, list.length), moved);
  }

  @override
  Future<List<Message>> allHistory(String community, {int limit = 50}) async {
    final channels = channelsByCommunity[community] ?? const <Channel>[];
    final merged =
        <Message>[
          for (final channel in channels)
            ...historyByChannel[channel.id] ?? const <Message>[],
        ]..sort((a, b) {
          if (a.at != b.at) return a.at.compareTo(b.at);
          return a.id.compareTo(b.id);
        });
    if (limit > 0 && merged.length > limit) {
      return merged.sublist(merged.length - limit);
    }
    return merged;
  }

  @override
  Future<HistoryPage> history(
    String community,
    String channel, {
    int limit = 200,
    Message? before,
  }) async {
    historyCalls++;
    final all = historyByChannel[channel] ?? const <Message>[];
    final older = before == null
        ? all
        : all.where((message) => _olderThan(message, before)).toList();
    final hasMore = limit > 0 && older.length > limit;
    return HistoryPage(
      messages: hasMore
          ? older.sublist(older.length - limit)
          : List<Message>.of(older),
      more: hasMore,
      keyRotatedAt: keyRotatedAtByChannel[channel] ?? 0,
    );
  }

  @override
  Future<HistoryPage> historyFrom(
    String community,
    String channel, {
    required int at,
    required String id,
    int limit = 200,
  }) async {
    final all = historyByChannel[channel] ?? const <Message>[];
    final from = all
        .where((m) => m.at > at || (m.at == at && m.id.compareTo(id) >= 0))
        .toList();
    return HistoryPage(
      messages: from.take(limit).toList(),
      more: true,
      keyRotatedAt: keyRotatedAtByChannel[channel] ?? 0,
    );
  }

  /// openChannel composes the fake's granular readers, mirroring the real
  /// composite ChannelService.Open (RPC_TODO R3).
  @override
  Future<OpenChannelPage> openChannel(
    String community,
    String channel, {
    int limit = 50,
  }) async {
    final page = await history(community, channel, limit: limit);
    final replies = await threadReplies(
      community: community,
      channel: channel,
      root: '',
    );
    final targets = page.messages
        .map((message) => message.id)
        .where((id) => id.isNotEmpty)
        .toList();
    final reactions = await reactionSummaries(
      community: community,
      channel: channel,
      targets: targets,
    );
    final pinned = await pins(community: community, channel: channel);
    final roleDefs = await roles(community);
    return OpenChannelPage(
      messages: page.messages,
      more: page.more,
      keyRotatedAt: page.keyRotatedAt,
      threadReplies: replies.replies,
      reactions: reactions,
      pins: pinned,
      roles: roleDefs,
    );
  }

  /// keyRotatedAtByChannel seeds a channel's CORD-06 rotation time for the
  /// "KEY ROTATED" timeline divider.
  final Map<String, int> keyRotatedAtByChannel = <String, int>{};

  @override
  Future<Message?> messageById({
    required String community,
    required String channel,
    required String id,
  }) async {
    for (final message in historyByChannel[channel] ?? const <Message>[]) {
      if (message.id == id) return message;
    }
    return null;
  }

  static bool _olderThan(Message message, Message cursor) {
    if (message.at != cursor.at) return message.at < cursor.at;
    return message.id.compareTo(cursor.id) < 0;
  }

  @override
  Future<void> setReadMarker({
    required String community,
    required String channel,
    required int at,
  }) async {
    final key = '$community/$channel';
    if (at > (readMarkers[key] ?? 0)) readMarkers[key] = at;
  }

  @override
  Future<void> setLastView({
    required String community,
    String channel = '',
  }) async {
    lastView = LastViewRef(community: community, channel: channel);
  }

  @override
  Future<Message> sendMessage({
    required String community,
    required String channel,
    required String text,
    String quoteId = '',
    String quoteAuthor = '',
    String subject = '',
    List<MediaAttachment> media = const <MediaAttachment>[],
    List<String> roleMentions = const <String>[],
    List<EmojiFavorite> emojis = const <EmojiFavorite>[],
  }) async {
    sent.add(text);
    sentRoleMentions.add(List<String>.of(roleMentions));
    sentQuoteIds.add(quoteId);
    sentQuoteAuthors.add(quoteAuthor);
    sentSubjects.add(subject);
    sentMedia.add(List<MediaAttachment>.of(media));
    sentEmojis.add(List<EmojiFavorite>.of(emojis));
    return nextSend ??
        Message(
          community: community,
          channel: channel,
          author: activeAccount,
          content: text,
          at: 0,
          expiresAt: 0,
          id: 'sent-$text',
          quoteId: quoteId,
          quoteAuthor: quoteAuthor,
          subject: subject,
          media: media,
          emojis: <String, String>{
            for (final emoji in emojis) emoji.shortcode: emoji.url,
          },
        );
  }

  /// sentSubjects records the titled-post subjects passed to each sendMessage.
  final List<String> sentSubjects = <String>[];

  /// sentMedia records the attachments passed to each sendMessage.
  final List<List<MediaAttachment>> sentMedia = <List<MediaAttachment>>[];

  /// sentEmojis records the NIP-30 definitions passed to each sendMessage.
  final List<List<EmojiFavorite>> sentEmojis = <List<EmojiFavorite>>[];

  /// emojiFavoriteList backs emojiFavorites: the NIP-51 favorites a test wants
  /// the composer to offer.
  List<EmojiFavorite> emojiFavoriteList = const <EmojiFavorite>[];

  /// emojiPackList backs emojiPacks: the grouped picker entries a test wants.
  List<EmojiPack> emojiPackList = const <EmojiPack>[];

  /// emojiFavoriteSetAddresses backs the pack star state: the `30030:...`
  /// coordinates the fake account has favorited.
  Set<String> emojiFavoriteSetAddresses = <String>{};

  /// emojiPackFavoriteCalls records every pack star toggle.
  final List<({String naddr, bool favorite})> emojiPackFavoriteCalls =
      <({String naddr, bool favorite})>[];

  @override
  Future<List<EmojiFavorite>> emojiFavorites({bool refresh = false}) async {
    emojiFavoriteSets = Set<String>.of(emojiFavoriteSetAddresses);
    return emojiFavoriteList;
  }

  @override
  Future<List<EmojiPack>> emojiPacks({bool refresh = false}) async {
    emojiFavoriteSets = Set<String>.of(emojiFavoriteSetAddresses);
    return emojiPackList;
  }

  @override
  Future<bool> setEmojiPackFavorite({
    required String naddr,
    required bool favorite,
    String address = '',
    String account = '',
  }) async {
    emojiPackFavoriteCalls.add((naddr: naddr, favorite: favorite));
    if (favorite) {
      emojiFavoriteSetAddresses.add(address);
    } else {
      emojiFavoriteSetAddresses.remove(address);
    }
    emojiFavoriteSets = Set<String>.of(emojiFavoriteSetAddresses);
    emojiFavoritesRevision.value++;
    return favorite;
  }

  /// uploadMediaResult is the pointer uploadMedia returns (defaults to a plain
  /// URL). uploadMediaCalls records each upload's content type.
  MediaRef uploadMediaResult = const MediaRef(url: 'https://blossom.example/x');
  final List<String> uploadMediaCalls = <String>[];

  @override
  Future<MediaRef> uploadMedia({
    required String contentType,
    required Uint8List data,
    String server = '',
    String account = '',
    bool encrypt = true,
  }) async {
    uploadMediaCalls.add(contentType);
    return uploadMediaResult;
  }

  /// communityMediaCalls records each setCommunityMedia call.
  final List<({String community, MediaRef? icon, bool clearIcon, MediaRef? banner, bool clearBanner})>
  communityMediaCalls = [];

  @override
  Future<void> setCommunityMedia({
    required String community,
    MediaRef? icon,
    bool clearIcon = false,
    MediaRef? banner,
    bool clearBanner = false,
  }) async {
    communityMediaCalls.add((
      community: community,
      icon: icon,
      clearIcon: clearIcon,
      banner: banner,
      clearBanner: clearBanner,
    ));
  }

  /// sentTyping records each sendTyping call as "community/channel".
  final List<String> sentTyping = <String>[];

  @override
  Future<void> sendTyping({
    required String community,
    required String channel,
  }) async {
    sentTyping.add('$community/$channel');
  }

  @override
  Future<SyncStatus> status() async => syncStatus;

  /// threadRepliesByRoot backs the thread view; threadSummariesByRoot the
  /// timeline's grouped rows. Both update on sendThreadReply.
  Map<String, List<ThreadReply>> threadRepliesByRoot =
      <String, List<ThreadReply>>{};
  Map<String, ThreadSummary> threadSummariesByRoot = <String, ThreadSummary>{};
  final List<String> sentThreadReplies = <String>[];

  @override
  Future<ThreadReply> sendThreadReply({
    required String community,
    required String channel,
    required String root,
    required String parent,
    required String rootAuthor,
    required String parentAuthor,
    required String text,
    String quoteId = '',
    String quoteAuthor = '',
    List<MediaAttachment> media = const <MediaAttachment>[],
    List<EmojiFavorite> emojis = const <EmojiFavorite>[],
  }) async {
    sentThreadReplies.add(text);
    final reply = ThreadReply(
      community: community,
      channel: channel,
      author: activeAccount,
      content: text,
      at: DateTime.now().millisecondsSinceEpoch,
      expiresAt: 0,
      id: 'thread-${sentThreadReplies.length}-$text',
      root: root,
      parent: parent,
      rootAuthor: rootAuthor,
      parentAuthor: parentAuthor,
      quoteId: quoteId,
      quoteAuthor: quoteAuthor,
      media: media,
      emojis: <String, String>{
        for (final emoji in emojis) emoji.shortcode: emoji.url,
      },
    );
    (threadRepliesByRoot[root] ??= <ThreadReply>[]).add(reply);
    final existing = threadSummariesByRoot[root];
    threadSummariesByRoot[root] = ThreadSummary(
      root: root,
      count: (existing?.count ?? 0) + 1,
      lastAt: reply.at,
      lastAuthor: reply.author,
    );
    return reply;
  }

  @override
  Future<ThreadReplyPage> threadReplies({
    required String community,
    required String channel,
    required String root,
    int limit = 200,
    ThreadReply? before,
  }) async {
    final replyList = root.isEmpty
        ? threadRepliesByRoot.values.expand((replies) => replies).toList()
        : List<ThreadReply>.of(
            threadRepliesByRoot[root] ?? const <ThreadReply>[],
          );
    replyList.sort((a, b) {
      if (a.at != b.at) return a.at.compareTo(b.at);
      return a.id.compareTo(b.id);
    });
    return ThreadReplyPage(replies: replyList, more: false);
  }

  @override
  Future<Map<String, ThreadSummary>> threadSummaries({
    required String community,
    required String channel,
    List<String> roots = const <String>[],
  }) async {
    if (roots.isEmpty) {
      return Map<String, ThreadSummary>.of(threadSummariesByRoot);
    }
    return <String, ThreadSummary>{
      for (final root in roots)
        if (threadSummariesByRoot[root] != null)
          root: threadSummariesByRoot[root]!,
    };
  }

  /// reactionsByTarget backs the timeline's reaction pills; sendReaction and
  /// retractReaction mutate it so a toggle test can observe the result.
  Map<String, List<Reaction>> reactionsByTarget = <String, List<Reaction>>{};
  final List<String> sentReactions = <String>[];

  /// rawEventsByTarget backs the "Copy Event JSON" action.
  Map<String, String> rawEventsByTarget = <String, String>{};

  @override
  Future<String?> rawEvent({
    required String community,
    required String channel,
    required String id,
  }) async => rawEventsByTarget[id];

  @override
  Future<Map<String, List<Reaction>>> reactionSummaries({
    required String community,
    required String channel,
    List<String> targets = const <String>[],
  }) async {
    if (targets.isEmpty) {
      return Map<String, List<Reaction>>.of(reactionsByTarget);
    }
    return <String, List<Reaction>>{
      for (final target in targets)
        if (reactionsByTarget[target] != null)
          target: reactionsByTarget[target]!,
    };
  }

  @override
  Future<String> sendReaction({
    required String community,
    required String channel,
    required String target,
    String targetAuthor = '',
    required String content,
    String emojiUrl = '',
  }) async {
    sentReactions.add(content);
    final key = content == '+' ? '👍' : (content == '-' ? '👎' : content);
    final id = 'reaction-$target-$key';
    final list = List<Reaction>.of(
      reactionsByTarget[target] ?? const <Reaction>[],
    );
    final index = list.indexWhere((reaction) => reaction.key == key);
    if (index >= 0) {
      final existing = list[index];
      list[index] = Reaction(
        key: existing.key,
        url: existing.url,
        count: existing.count + (existing.mine ? 0 : 1),
        mine: true,
        reactors: <String>[...existing.reactors, activeAccount],
        mineId: existing.mineId.isEmpty ? id : existing.mineId,
      );
    } else {
      list.add(
        Reaction(
          key: key,
          url: emojiUrl,
          count: 1,
          mine: true,
          reactors: <String>[activeAccount],
          mineId: id,
        ),
      );
    }
    reactionsByTarget[target] = list;
    return id;
  }

  @override
  Future<void> retractReaction({
    required String community,
    required String channel,
    required String id,
  }) async {
    for (final entry in reactionsByTarget.entries) {
      final list = List<Reaction>.of(entry.value);
      final index = list.indexWhere((reaction) => reaction.mineId == id);
      if (index < 0) continue;
      final existing = list[index];
      if (existing.count <= 1) {
        list.removeAt(index);
      } else {
        list[index] = Reaction(
          key: existing.key,
          url: existing.url,
          count: existing.count - 1,
          mine: false,
          reactors: existing.reactors
              .where((pubkey) => pubkey != activeAccount)
              .toList(),
        );
      }
      reactionsByTarget[entry.key] = list;
      return;
    }
  }

  @override
  Future<SyncResult> syncCommunity(String community, {bool full = false}) async {
    syncFullCalls.add(full);
    // Mirror the engine: an explicit sync clears the cumulative drop count.
    syncStatus = SyncStatus(
      droppedEvents: 0,
      running: syncStatus.running,
      relays: syncStatus.relays,
    );
    return const SyncResult(stored: 0, cursor: 0);
  }

  @override
  Stream<Presence> presence({
    required String community,
    required String channel,
  }) => presenceEvents.stream;

  @override
  Future<String> voiceRoom({
    required String community,
    required String channel,
  }) async => rooms[channel] ?? 'room';

  @override
  @override
  Future<void> makeChannelPrivate(String community, String channel) async {
    securityCalls.add('private');
    final list = channelsByCommunity[community];
    if (list == null) return;
    final index = list.indexWhere((c) => c.id == channel);
    if (index < 0) return;
    final old = list[index];
    list[index] = Channel(
      id: old.id,
      name: old.name,
      private: true,
      epoch: old.epoch + 1,
      lastMessageAt: old.lastMessageAt,
      voiceParticipants: old.voiceParticipants,
      order: old.order,
      view: old.view,
      category: old.category,
    );
  }

  @override
  Future<void> makeChannelPublic(
    String community,
    String channel,
    String name,
  ) async {
    securityCalls.add('public');
    await updateChannel(
      community: community,
      channel: channel,
      name: name,
      private: false,
    );
  }

  @override
  Future<void> restrictChannelWriters(String community, String channel) async {
    securityCalls.add('restrict');
  }

  @override
  Future<void> openChannelWriters(String community, String channel) async {
    securityCalls.add('open');
  }

  @override
  Future<int> backfillChannelAccess(String community, String channel) async {
    securityCalls.add('backfill');
    return 3;
  }

  @override
  Future<void> stopWriter({
    required String community,
    required String channel,
    required String member,
    required int from,
  }) async {
    securityCalls.add('stop:$member');
  }

  @override
  Future<List<HeldPost>> heldPosts(String community, String channel) async =>
      heldPostsForChannel;

  @override
  Future<List<WriterEntry>> channelWriters(
    String community,
    String channel,
  ) async => writersForChannel;

  @override
  Future<void> sendDirective({
    required String community,
    required String channel,
    required String target,
    required String verb,
    String to = '',
  }) async {
    sentDirectives.add((target, verb, to));
  }

  @override
  Future<DirectiveState> directiveState({
    required String community,
    required String channel,
    required String target,
  }) async {
    return const DirectiveState(
      muted: false,
      deafened: false,
      moveTo: '',
      disconnect: false,
    );
  }

  bool canModerateResult = false;

  @override
  Future<bool> canModerate({
    required String community,
    required String target,
    required int bit,
  }) async {
    return canModerateResult;
  }

  Future<List<CallParticipant>> callParticipants({
    required String community,
    required String channel,
  }) async => participantsByChannel[channel] ?? const <CallParticipant>[];

  /// brokerTarget is the rendezvous target the fake converges on.
  String brokerTarget = 'https://broker.example';

  /// brokerToken is the SFU token the fake returns; an empty url/token keeps
  /// LiveKit from being constructed in widget tests.
  BrokerToken brokerToken = const BrokerToken(
    identity: 'sfu-fake',
    token: '',
    url: '',
  );

  @override
  Future<Rendezvous> rendezvous({
    required String community,
    required String channel,
    String origin = '',
  }) async => Rendezvous(target: brokerTarget, migrate: false);

  @override
  Future<BrokerGrant> brokerGrant({
    required String community,
    required String channel,
    required String broker,
  }) async => BrokerGrant(
    room: rooms[channel] ?? 'room',
    url: '$broker/.well-known/concord/av/${rooms[channel] ?? 'room'}',
    authorization: 'Nostr fake',
  );

  @override
  Future<BrokerToken> fetchBrokerToken(BrokerGrant grant) async => brokerToken;

  @override
  Future<void> joinCall({
    required String community,
    required String channel,
    required String broker,
    required String identity,
  }) async {
    joinedCalls.add(identity);
  }

  @override
  Future<void> leaveCall({
    required String community,
    required String channel,
  }) async {
    leftCalls.add(channel);
  }

  /// sentDirectInvites records each sendDirectInvite call.
  final List<({String community, String recipient})> sentDirectInvites =
      <({String community, String recipient})>[];

  @override
  Future<void> sendDirectInvite({
    required String community,
    required String recipient,
    String label = '',
    int expiresAt = 0,
  }) async {
    sentDirectInvites.add((community: community, recipient: recipient));
  }

  @override
  Future<List<Member>> listMembers(
    String community, {
    List<String> pubkeys = const <String>[],
  }) async {
    listMembersCalls++;
    final all = membersByCommunity[community] ?? const <Member>[];
    if (pubkeys.isEmpty) return all;
    final wanted = pubkeys.toSet();
    return all.where((member) => wanted.contains(member.pubkey)).toList();
  }

  int listMemberPageCalls = 0;
  final List<String> memberQueries = <String>[];
  // memberPageRequests records each page request as [offset, limit], so a test
  // can assert the panel pages rather than loading the whole memberlist.
  final List<List<int>> memberPageRequests = <List<int>>[];

  /// owner is the pubkey the fake treats as the community owner, so the grouped
  /// page can mark the owner's section like the engine does.
  String owner = 'me';

  Role? _roleById(String id) {
    for (final role in roleList) {
      if (role.id == id) return role;
    }
    return null;
  }

  /// _memberGroup mirrors the engine's member section: "owner", the most senior
  /// server-scope role id, or "" for roleless members.
  String _memberGroup(Member member) {
    if (member.pubkey == owner) return 'owner';
    Role? best;
    for (final id in member.roleIds) {
      final role = _roleById(id);
      if (role == null || !role.scopeServer) continue;
      if (best == null ||
          role.position < best.position ||
          (role.position == best.position && role.id.compareTo(best.id) < 0)) {
        best = role;
      }
    }
    return best?.id ?? '';
  }

  int _groupRank(String id) => id == 'owner' ? 0 : (id.isEmpty ? 2 : 1);

  Member _withGroup(Member member) => Member(
    pubkey: member.pubkey,
    present: member.present,
    kicked: member.kicked,
    roleIds: member.roleIds,
    groupId: _memberGroup(member),
  );

  @override
  Future<MemberPage> listMemberPage({
    required String community,
    String query = '',
    int offset = 0,
    int limit = 0,
    bool grouped = false,
  }) async {
    listMemberPageCalls++;
    memberQueries.add(query);
    memberPageRequests.add(<int>[offset, limit]);
    final all = membersByCommunity[community] ?? const <Member>[];
    final q = query.toLowerCase();
    // Mirrors the engine's filter: a query matches the pubkey hex, a cached
    // kind-0 label (name/display_name), or the shortened npub (GUI-62).
    final filtered = q.isEmpty
        ? all
        : all.where((member) {
            if (member.pubkey.toLowerCase().contains(q)) return true;
            final label = (profilesByPubkey[member.pubkey]?.label ?? '')
                .toLowerCase();
            if (label.isNotEmpty && label.contains(q)) return true;
            return shortNpub(member.pubkey).toLowerCase().startsWith(q);
          }).toList();
    final total = filtered.length;
    final start = offset.clamp(0, total);
    final end = limit <= 0 ? total : (start + limit).clamp(start, total);
    if (!grouped) {
      return MemberPage(members: filtered.sublist(start, end), total: total);
    }
    final keyed =
        <({Member member, String group})>[
          for (final member in filtered)
            (member: member, group: _memberGroup(member)),
        ]..sort((a, b) {
          final rank = _groupRank(a.group).compareTo(_groupRank(b.group));
          if (rank != 0) return rank;
          final pos = (_roleById(a.group)?.position ?? 0).compareTo(
            _roleById(b.group)?.position ?? 0,
          );
          if (pos != 0) return pos;
          final id = a.group.compareTo(b.group);
          if (id != 0) return id;
          return a.member.pubkey.compareTo(b.member.pubkey);
        });
    final counts = <String, int>{};
    for (final entry in keyed) {
      counts[entry.group] = (counts[entry.group] ?? 0) + 1;
    }
    return MemberPage(
      members: <Member>[
        for (final entry in keyed.sublist(start, end)) _withGroup(entry.member),
      ],
      total: total,
      groupCounts: counts,
    );
  }

  @override
  Future<CommunityPermissions> permissions(String community) async =>
      permissionsResult;

  /// canActResult overrides the mask returned by canAct (null = derive from
  /// permissionsResult, treating the owner as able to act on anyone).
  int? canActResult;

  @override
  Future<int> canAct({
    required String community,
    required String target,
    required int bits,
  }) async {
    final override = canActResult;
    if (override != null) return override & bits;
    if (permissionsResult.owner) return bits;
    return permissionsResult.permissions & bits;
  }

  @override
  Future<List<Role>> roles(String community) async => roleList;

  final List<String> activatedRolesV2 = <String>[];

  @override
  Future<void> activateRolesV2(String community) async {
    activatedRolesV2.add(community);
    permissionsResult = CommunityPermissions(
      permissions: permissionsResult.permissions,
      owner: permissionsResult.owner,
      rolesV2: true,
    );
  }

  @override
  Future<({String scope, List<ChannelOverwrite> overwrites})>
  channelOverwrites({
    required String community,
    required String channel,
  }) async => (
    scope: channel,
    overwrites: List<ChannelOverwrite>.unmodifiable(
      overwritesByChannel[channel] ?? const <ChannelOverwrite>[],
    ),
  );

  @override
  Future<void> setChannelOverwrite({
    required String community,
    required String channel,
    String scope = '',
    required String kind,
    String target = '',
    int allow = 0,
    int deny = 0,
  }) async {
    savedOverwrites.add((community, channel, kind, target, allow, deny));
    final effective = scope.isNotEmpty ? scope : channel;
    final list = <ChannelOverwrite>[...?overwritesByChannel[effective]]
      ..removeWhere(
        (overwrite) => overwrite.kind == kind && overwrite.target == target,
      );
    if (allow != 0 || deny != 0) {
      list.add(
        ChannelOverwrite(kind: kind, target: target, allow: allow, deny: deny),
      );
    }
    overwritesByChannel[effective] = list;
  }

  @override
  Future<List<OverwriteScope>> allOverwrites(String community) async => [
    for (final entry in overwritesByChannel.entries)
      if (entry.value.isNotEmpty)
        OverwriteScope(scope: entry.key, overwrites: entry.value),
  ];

  @override
  Future<void> setChannelSync({
    required String community,
    required String channel,
    String category = '',
  }) async {
    if (category.isEmpty) {
      syncsByChannel.remove(channel);
    } else {
      syncsByChannel[channel] = category;
    }
  }

  /// upsertedRoles records role edits so a test can assert the Roles v2 fields
  /// (rank/display/mentionable) survive the dialog -> API round trip.
  final List<Role> upsertedRoles = <Role>[];

  @override
  Future<Role> upsertRole({
    required String community,
    String id = '',
    required String name,
    required int permissions,
    required int position,
    int color = 0,
    String scopeChannel = '',
    String rank = '',
    bool display = false,
    bool mentionable = false,
  }) async {
    final role = Role(
      id: id.isEmpty ? 'new-role' : id,
      name: name,
      permissions: permissions,
      position: position,
      color: color,
      scopeServer: scopeChannel.isEmpty,
      scopeChannel: scopeChannel,
      rank: rank,
      display: display,
      mentionable: mentionable,
    );
    upsertedRoles.add(role);
    return role;
  }

  /// Guestbook moderation calls recorded for widget tests.
  final List<(String, int)> timeouts = <(String, int)>[];
  final List<(String, String)> nicknames = <(String, String)>[];

  @override
  Future<void> setTimeout({
    required String community,
    required String member,
    required int until,
  }) async {
    timeouts.add((member, until));
  }

  @override
  Future<void> setNickname({
    required String community,
    required String member,
    required String name,
  }) async {
    nicknames.add((member, name));
  }

  final List<String> metadataSaves = <String>[];

  @override
  Future<void> setMetadata({
    required String community,
    required String name,
    required String description,
    required List<String> relays,
    required int messageExpiration,
  }) async {
    metadataSaves.add(name);
  }

  @override
  Future<List<String>> banlist(String community) async => bans;

  /// profileRequests records every pubkey whose kind-0 was requested, so a test
  /// can assert the member panel resolves only visible rows.
  final List<String> profileRequests = <String>[];

  @override
  Future<Map<String, Profile>> profiles({
    String community = '',
    required List<String> pubkeys,
  }) async {
    profileRequests.addAll(pubkeys);
    return <String, Profile>{
      for (final pubkey in pubkeys)
        if (profilesByPubkey[pubkey] != null) pubkey: profilesByPubkey[pubkey]!,
    };
  }

  /// publishedProfiles records every kind-0 edit, so a test can assert what the
  /// editor published and that the profile cache now serves it.
  final List<Profile> publishedProfiles = <Profile>[];

  @override
  Future<Profile> publishProfile({
    String account = '',
    required String name,
    required String displayName,
    required String about,
    required String picture,
    required String nip05,
    bool bot = false,
  }) async {
    final profile = Profile(
      pubkey: account.isEmpty ? activeAccount : account,
      name: name.trim(),
      displayName: displayName.trim(),
      about: about.trim(),
      picture: picture.trim(),
      nip05: nip05.trim(),
      bot: bot,
    );
    publishedProfiles.add(profile);
    profilesByPubkey[profile.pubkey] = profile;
    return profile;
  }

  @override
  Future<Uint8List?> getMedia(MediaRef pointer) async {
    mediaRequests.add(pointer.url);
    mediaPointers.add(pointer);
    return mediaByUrl[pointer.url];
  }

  /// mediaPointers records each getMedia pointer, so a test can assert the
  /// decryption parameters (key/nonce/hash) the renderer passed through.
  final List<MediaRef> mediaPointers = <MediaRef>[];

  /// referencePreviews maps a message reference to its preview card; a missing
  /// entry resolves to null (nothing to show), like a real fetch failure.
  Map<String, ReferencePreview> referencePreviews =
      <String, ReferencePreview>{};

  @override
  Future<ReferencePreview?> resolveReference(
    String reference, {
    int timeoutMs = 0,
  }) async => referencePreviews[reference];

  /// discoverCommunities backs DiscoverScreen; listDiscoverCalls counts loads.
  List<DiscoveredCommunity> discoverCommunities = <DiscoveredCommunity>[];
  int listDiscoverCalls = 0;

  /// discoverNextCursor is the page-end cursor the fake reports for the first
  /// page (0 = no more). discoverMore/discoverMoreCursor back load-more.
  int discoverNextCursor = 0;
  List<DiscoveredCommunity> discoverMore = <DiscoveredCommunity>[];
  int discoverMoreCursor = 0;

  @override
  Stream<DiscoverUpdate> streamDiscoverCommunities({
    int limit = 0,
    int until = 0,
  }) {
    listDiscoverCalls++;
    final list = until == 0 ? discoverCommunities : discoverMore;
    final cursor = until == 0 ? discoverNextCursor : discoverMoreCursor;
    return Stream<DiscoverUpdate>.fromIterable(<DiscoverUpdate>[
      for (final community in list) DiscoverListing(community),
      DiscoverPageEnd(cursor),
    ]);
  }

  @override
  Future<List<PinnedMessage>> pins({
    required String community,
    required String channel,
  }) async => pinsByChannel[channel] ?? const <PinnedMessage>[];

  @override
  Future<void> pinMessage({
    required String community,
    required String channel,
    required String message,
  }) async {
    pinnedMessages.add(message);
    final list = pinsByChannel.putIfAbsent(channel, () => <PinnedMessage>[]);
    if (list.any((pin) => pin.id == message)) return;
    Message? source;
    for (final candidate in historyByChannel[channel] ?? const <Message>[]) {
      if (candidate.id == message) {
        source = candidate;
        break;
      }
    }
    list.add(
      PinnedMessage(
        id: message,
        community: community,
        channel: channel,
        author: source?.author ?? activeAccount,
        content: source?.content ?? message,
        at: source?.at ?? 0,
        edited: false,
      ),
    );
  }

  @override
  Future<void> unpinMessage({
    required String community,
    required String channel,
    required String message,
  }) async {
    unpinnedMessages.add(message);
    pinsByChannel[channel] = (pinsByChannel[channel] ?? <PinnedMessage>[])
        .where((pin) => pin.id != message)
        .toList();
  }

  /// DM (Inbox) state. dmConversationList backs the list; dmMessagesByPeer the
  /// per-peer threads. sentDms and dmReadMarkers record calls for assertions.
  List<DmConversation> dmConversationList = <DmConversation>[];
  Map<String, List<DmMessage>> dmMessagesByPeer = <String, List<DmMessage>>{};
  final List<String> sentDms = <String>[];
  final List<int> dmReadMarkers = <int>[];
  String dmSendWarning = '';

  @override
  Future<List<DmConversation>> dmConversations({String account = ''}) async =>
      dmConversationList;

  @override
  Future<DmPage> dmMessages({
    required String peer,
    String account = '',
    int limit = 200,
    int before = 0,
  }) async => DmPage(
    messages: List<DmMessage>.of(dmMessagesByPeer[peer] ?? const <DmMessage>[]),
    more: false,
  );

  @override
  Future<({DmMessage message, String warning})> sendDm({
    required String peer,
    required String text,
    String account = '',
  }) async {
    sentDms.add(text);
    final message = DmMessage(
      id: 'dm-$text',
      peer: peer,
      author: activeAccount,
      content: text,
      at: 2000,
      outgoing: true,
    );
    (dmMessagesByPeer[peer] ??= <DmMessage>[]).add(message);
    return (message: message, warning: dmSendWarning);
  }

  @override
  Future<void> markDmRead({
    required String peer,
    required int at,
    String account = '',
  }) async {
    dmReadMarkers.add(at);
  }

  final List<({String peer, bool muted})> dmMutes =
      <({String peer, bool muted})>[];
  final List<({String peer, bool blocked})> dmBlocks =
      <({String peer, bool blocked})>[];

  @override
  Future<void> setDmMuted({
    required String peer,
    required bool muted,
    String account = '',
  }) async {
    dmMutes.add((peer: peer, muted: muted));
    dmConversationList = <DmConversation>[
      for (final conversation in dmConversationList)
        conversation.peer == peer
            ? DmConversation(
                peer: conversation.peer,
                lastAt: conversation.lastAt,
                lastText: conversation.lastText,
                unread: conversation.unread,
                muted: muted,
                request: conversation.request,
                blocked: conversation.blocked,
              )
            : conversation,
    ];
  }

  @override
  Future<void> blockDm({
    required String peer,
    required bool blocked,
    String account = '',
  }) async {
    dmBlocks.add((peer: peer, blocked: blocked));
    dmConversationList = <DmConversation>[
      for (final conversation in dmConversationList)
        conversation.peer == peer
            ? DmConversation(
                peer: conversation.peer,
                lastAt: conversation.lastAt,
                lastText: conversation.lastText,
                unread: conversation.unread,
                muted: conversation.muted,
                request: conversation.request,
                blocked: blocked,
              )
            : conversation,
    ];
  }

  /// Inbox (invite) state.
  List<InboxInvite> inboxInviteList = <InboxInvite>[];
  final List<({String link, bool handled})> inviteHandled =
      <({String link, bool handled})>[];

  @override
  Future<List<InboxInvite>> listInvites({String account = ''}) async =>
      inboxInviteList;

  @override
  Future<void> markInviteHandled({
    required String link,
    required bool handled,
    String account = '',
  }) async {
    inviteHandled.add((link: link, handled: handled));
    inboxInviteList = <InboxInvite>[
      for (final invite in inboxInviteList)
        (invite.id == link || invite.link == link)
            ? InboxInvite(
                id: invite.id,
                kind: invite.kind,
                link: invite.link,
                signer: invite.signer,
                relays: invite.relays,
                from: invite.from,
                at: invite.at,
                handled: handled,
              )
            : invite,
    ];
  }

  /// joinedInboxInvites records each joinInboxInvite id.
  final List<String> joinedInboxInvites = <String>[];

  @override
  Future<String> joinInboxInvite({
    required String id,
    String account = '',
  }) async {
    joinedInboxInvites.add(id);
    return id;
  }

  /// Mention-box state.
  List<InboxMention> inboxMentionList = <InboxMention>[];
  int mentionsReadAt = 0;
  final List<int> mentionsReadCalls = <int>[];

  @override
  Future<({List<InboxMention> mentions, int readAt})> listMentions({
    String account = '',
  }) async => (mentions: inboxMentionList, readAt: mentionsReadAt);

  @override
  Future<void> markMentionsRead({required int at, String account = ''}) async {
    mentionsReadCalls.add(at);
    if (at > mentionsReadAt) mentionsReadAt = at;
  }

  /// System (release notes) read state.
  String systemReadVersion = '';
  final List<String> systemReadMarks = <String>[];

  @override
  Future<String> getSystemRead() async => systemReadVersion;

  @override
  Future<void> markSystemRead(String version) async {
    systemReadMarks.add(version);
    systemReadVersion = version;
  }
}
