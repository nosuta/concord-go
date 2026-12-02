import 'dart:convert';
import 'dart:typed_data';

import 'package:fixnum/fixnum.dart';
import 'package:flutter/foundation.dart' show ValueNotifier;
import 'package:godash/bridge/backpressure.dart';
import 'package:http/http.dart' as http;
import 'package:logging/logging.dart';

import 'package:concord/pb/account.godash.dart';
import 'package:concord/pb/account.pb.dart';
import 'package:concord/pb/admin.godash.dart';
import 'package:concord/pb/admin.pb.dart';
import 'package:concord/pb/app.godash.dart';
import 'package:concord/pb/app.pb.dart' as apppb;
import 'package:concord/pb/channel.godash.dart';
import 'package:concord/pb/channel.pb.dart';
import 'package:concord/pb/community.godash.dart';
import 'package:concord/pb/community.pb.dart';
import 'package:concord/pb/discover.godash.dart';
import 'package:concord/pb/discover.pb.dart';
import 'package:concord/pb/dm.godash.dart';
import 'package:concord/pb/dm.pb.dart' as dmpb;
import 'package:concord/pb/emoji.godash.dart';
import 'package:concord/pb/emoji.pb.dart' as emojipb;
import 'package:concord/pb/event.godash.dart';
import 'package:concord/pb/event.pb.dart';
import 'package:concord/pb/inbox.godash.dart';
import 'package:concord/pb/inbox.pb.dart' as inboxpb;
import 'package:concord/pb/invite.godash.dart';
import 'package:concord/pb/invite.pb.dart';
import 'package:concord/pb/message.godash.dart';
import 'package:concord/pb/message.pb.dart';
import 'package:concord/pb/message.pb.dart' as msgpb;
import 'package:concord/pb/pins.godash.dart';
import 'package:concord/pb/pins.pb.dart' as pinspb;
import 'package:concord/pb/profile.godash.dart';
import 'package:concord/pb/profile.pb.dart';
import 'package:concord/pb/reference.godash.dart';
import 'package:concord/pb/reference.pb.dart';
import 'package:concord/pb/sync.godash.dart';
import 'package:concord/pb/sync.pb.dart';
import 'package:concord/pb/voice.godash.dart';
import 'package:concord/pb/voice.pb.dart';
import 'package:concord/platform/url_route.dart';

/// Curated relay/broker set the GUI seeds a brand-new account with, from
/// onboarding, for the first identity only. Outbox is where it publishes, Inbox
/// narrows where it reads, and DM is the NIP-17 (kind 10050) set.
const List<String> accountDefaultOutboxRelays = <String>[
  'wss://relay.ditto.pub',
  'wss://asia.vectorapp.io/nostr',
];
const List<String> accountDefaultInboxRelays = <String>[
  'wss://relay.ditto.pub',
  'wss://asia.vectorapp.io/nostr',
];
const List<String> accountDefaultDmRelays = <String>['wss://auth.nostr1.com'];

/// accountDefaultBroker is the SFU broker origin seeded on a new account.
const String accountDefaultBroker = 'https://armada.buzz';

/// defaultRelays is the engine bootstrap fallback: it is sent to Initialize
/// before any account exists and backs the settings screen until the Go
/// settings load. It mirrors [accountDefaultOutboxRelays] so the fallback
/// matches the curated set onboarding seeds.
const List<String> defaultRelays = accountDefaultOutboxRelays;

/// MediaRef is a CORD-02 §6 encrypted-blob reference: the raw blob lives at
/// [url] and is decrypted with [key]/[nonce], then verified against [hash].
/// Fields are empty when the community published a plain URL.
class MediaRef {
  const MediaRef({
    required this.url,
    this.key = '',
    this.nonce = '',
    this.hash = '',
  });

  factory MediaRef.fromProto(MediaPointer message) => MediaRef(
    url: message.url,
    key: message.key,
    nonce: message.nonce,
    hash: message.hash,
  );

  MediaPointer toProto() =>
      MediaPointer(url: url, key: key, nonce: nonce, hash: hash);

  final String url;
  final String key;
  final String nonce;
  final String hash;

  bool get isEmpty => url.isEmpty;
  bool get encrypted => key.isNotEmpty && nonce.isNotEmpty;
}

/// MediaAttachment is one NIP-92 `imeta` attachment a message carries: a
/// Blossom blob, possibly AES-GCM encrypted. The GUI passes [key]/[nonce]/[hash]
/// to the media fetch ([MediaRef]) so the Go worker fetches, decrypts, and
/// verifies off the UI thread; the ciphertext never reaches Dart. [mime] lets
/// the renderer pick an image/video/audio/file presentation.
class MediaAttachment {
  const MediaAttachment({
    required this.url,
    this.mime = '',
    this.name = '',
    this.size = 0,
    this.dim = '',
    this.blurhash = '',
    this.algorithm = '',
    this.key = '',
    this.nonce = '',
    this.hash = '',
    this.fallbacks = const <String>[],
  });

  factory MediaAttachment.fromProto(Media message) => MediaAttachment(
    url: message.url,
    mime: message.mime,
    name: message.name,
    size: message.size.toInt(),
    dim: message.dim,
    blurhash: message.blurhash,
    algorithm: message.algorithm,
    key: message.key,
    nonce: message.nonce,
    hash: message.hash,
    fallbacks: message.fallbacks,
  );

  /// fromEventProto maps the live-event view (EventMedia is a standalone proto
  /// declaration mirroring Media).
  factory MediaAttachment.fromEventProto(EventMedia message) => MediaAttachment(
    url: message.url,
    mime: message.mime,
    name: message.name,
    size: message.size.toInt(),
    dim: message.dim,
    blurhash: message.blurhash,
    algorithm: message.algorithm,
    key: message.key,
    nonce: message.nonce,
    hash: message.hash,
    fallbacks: message.fallbacks,
  );

  final String url;
  final String mime;
  final String name;
  final int size;
  final String dim;
  final String blurhash;

  /// algorithm/key/nonce describe the AES-GCM blob encryption, empty when the
  /// blob is plaintext. hash is the SHA-256 (hex) of the plaintext (`ox`).
  final String algorithm;
  final String key;
  final String nonce;
  final String hash;

  /// fallbacks are alternative mirror URLs for the same bytes.
  final List<String> fallbacks;

  bool get isEmpty => url.isEmpty;
  bool get encrypted => key.isNotEmpty && nonce.isNotEmpty;

  /// ref is the media pointer the engine fetch/decrypt uses.
  MediaRef get ref => MediaRef(url: url, key: key, nonce: nonce, hash: hash);

  /// toProto encodes the attachment for sending (NIP-92 imeta).
  Media toProto() => Media(
    url: url,
    mime: mime,
    name: name,
    size: Int64(size),
    dim: dim,
    blurhash: blurhash,
    algorithm: algorithm,
    key: key,
    nonce: nonce,
    hash: hash,
    fallbacks: fallbacks,
  );
}

/// EmojiFavorite is one NIP-30 custom emoji from the account's NIP-51 emoji
/// list (kind 10030) or one of the kind-30030 sets it references. [pack] is the
/// set title when the definition came from a set, else empty.
class EmojiFavorite {
  const EmojiFavorite({
    required this.shortcode,
    required this.url,
    this.pack = '',
  });

  /// The shortcode used inline as `:shortcode:`.
  final String shortcode;

  /// The image URL the shortcode renders as.
  final String url;

  /// The NIP-51 emoji set title, or empty for a list-level definition.
  final String pack;

  /// token is the literal text inserted into a message.
  String get token => ':$shortcode:';
}

/// usedCustomEmojis filters [favorites] down to the definitions whose
/// `:shortcode:` appears in [content], preserving list order and emitting a
/// shortcode once. The engine attaches NIP-30 tags for exactly these.
List<EmojiFavorite> usedCustomEmojis(
  String content,
  List<EmojiFavorite> favorites,
) {
  final out = <EmojiFavorite>[];
  final seen = <String>{};
  for (final emoji in favorites) {
    if (!seen.add(emoji.shortcode)) continue;
    if (content.contains(emoji.token)) out.add(emoji);
  }
  return out;
}

/// EmojiPack is one group in the custom-emoji picker: a NIP-51 kind-30030 set
/// (or the list-level "other favorites" group, whose [address] is empty).
class EmojiPack {
  const EmojiPack({
    required this.title,
    required this.emojis,
    this.address = '',
  });

  /// The set title; empty for the list-level group.
  final String title;

  /// The pack's emojis in list order.
  final List<EmojiFavorite> emojis;

  /// Canonical `30030:<pubkey>:<d>` coordinate; empty for list-level emojis.
  final String address;

  /// isUnpacked is true for the group of emojis that are not in a set.
  bool get isUnpacked => address.isEmpty;
}

/// Community is the Dart-side view of one local session.
class Community {
  const Community({
    required this.id,
    required this.account,
    required this.name,
    required this.description,
    required this.relays,
    required this.messageExpiration,
    required this.owner,
    this.icon,
    this.banner,
    this.unread = false,
  });

  factory Community.fromProto(CommunityInfo message) => Community(
    id: message.id,
    account: message.account,
    name: message.name,
    description: message.description,
    relays: message.relays.toList(),
    messageExpiration: message.messageExpiration.toInt(),
    owner: message.owner,
    icon: message.hasIcon() ? MediaRef.fromProto(message.icon) : null,
    banner: message.hasBanner() ? MediaRef.fromProto(message.banner) : null,
    unread: message.unread,
  );

  final String id;
  final String account;
  final String name;
  final String description;
  final List<String> relays;
  final int messageExpiration;
  final String owner;

  /// Optional CORD-02 §6 community icon and banner pointers.
  final MediaRef? icon;
  final MediaRef? banner;

  /// Store-derived unread snapshot: any channel has a chat message newer than
  /// its persisted read marker, or the community was never opened on this
  /// client (so a fresh install flags every community). The community rail flags
  /// these with a dot. It is only fresh for communities the layout does not
  /// currently have open; the open community reports live unread from its
  /// channel sidebar (GUI-54, GUI-67).
  final bool unread;

  String get displayName {
    if (name.isNotEmpty) return name;
    return id.length > 12 ? '${id.substring(0, 12)}…' : id;
  }
}

/// CommunityRail is one `CommunityService.List` answer: the account's rail plus
/// whether the engine is still fetching the community list.
///
/// An empty [communities] is not proof that the account belongs to none: on a
/// fresh store the local list is empty until the background Community List
/// fetch (CORD-02 §8) adopts the memberships. [pending] tells those two states
/// apart, so the rail shows its startup spinner rather than the "no
/// communities" empty state while the answer is still unknown.
class CommunityRail {
  const CommunityRail({required this.communities, this.pending = false});

  final List<Community> communities;
  final bool pending;
}

/// Channel is the Dart-side view of one channel of a community.
class Channel {
  const Channel({
    required this.id,
    required this.name,
    required this.private,
    required this.epoch,
    this.lastMessageAt = 0,
    this.voiceParticipants = const <String>[],
    this.order = '',
    this.view = 'chat',
    this.category = '',
    this.syncCategory = '',
    this.permissions,
  });

  factory Channel.fromProto(ChannelInfo message) => Channel(
    id: message.id,
    name: message.name,
    private: message.private,
    epoch: message.epoch.toInt(),
    lastMessageAt: message.lastMessageAt.toInt(),
    voiceParticipants: message.voiceParticipants.toList(),
    order: message.order,
    view: message.view.isEmpty ? 'chat' : message.view,
    category: message.category,
    syncCategory: message.syncCategory,
    permissions: message.permissions.toInt(),
  );

  final String id;
  final String name;
  final bool private;
  final int epoch;

  /// Newest stored message timestamp (unix milliseconds) at list time, or 0.
  /// The UI compares it against the persisted read marker to seed the unread
  /// badge without waiting for live events (GUI-26).
  final int lastMessageAt;

  /// Author pubkeys with fresh CORD-07 call presence, at list time. Live
  /// changes arrive as Presence events (GUI-20).
  final List<String> voiceParticipants;

  /// Fractional order key folded from the Control Plane (custom["nosuta/order"]).
  /// The channel list already arrives in display order; this is informational.
  final String order;

  /// CORD-03 §2 presentation hint: "chat" (default), "forum", or an unknown
  /// value a client renders as chat.
  final String view;

  /// The vsk 15 Category this channel is grouped under, or empty when
  /// uncategorized. A stale id (its Category was deleted) is treated as
  /// uncategorized by the sidebar.
  final String category;

  /// syncCategory is the vsk 17 Category whose overwrites this channel
  /// inherits, or empty. Grouping ([category]) does not imply this link.
  final String syncCategory;

  /// Effective permission bits the active account holds in this Channel
  /// (CORD-04 §8). Null means the caller did not receive engine bits (a
  /// hand-built Channel), in which case the UI treats the action as allowed.
  final int? permissions;

  bool get isForum => view == 'forum';

  String get displayName => name.isNotEmpty ? name : shortHex(id);
}

/// Category is the Dart-side view of a vsk 15 sidebar group (CORD-03 §4).
/// It carries no channel list: membership lives on each Channel's [category].
class Category {
  const Category({
    required this.id,
    required this.name,
    this.position = '',
  });

  factory Category.fromProto(CategoryInfo message) => Category(
    id: message.id,
    name: message.name,
    position: message.position,
  );

  final String id;
  final String name;

  /// Rank key used by the engine to order Categories; informational in the UI.
  final String position;

  String get displayName => name.isNotEmpty ? name : shortHex(id);
}

/// Message is the Dart-side view of one chat message.
/// RoleMention is one resolved CORD-04 §8 role ping: the role id and the name
/// and colour the composer/renderer uses for the `@name` token.
class RoleMention {
  const RoleMention({
    required this.roleId,
    required this.name,
    required this.color,
  });

  factory RoleMention.fromProto(RoleMentionInfo info) => RoleMention(
    roleId: info.roleId,
    name: info.name,
    color: info.color,
  );

  factory RoleMention.fromEventProto(EventRoleMentionInfo info) => RoleMention(
    roleId: info.roleId,
    name: info.name,
    color: info.color,
  );

  final String roleId;
  final String name;
  final int color;
}

class Message {
  const Message({
    required this.community,
    required this.channel,
    required this.author,
    required this.content,
    required this.at,
    required this.expiresAt,
    required this.id,
    this.quoteId = '',
    this.quoteAuthor = '',
    this.subject = '',
    this.emojis = const <String, String>{},
    this.media = const <MediaAttachment>[],
    this.roleMentions = const <RoleMention>[],
  });

  factory Message.fromProto(ChatMessage message) => Message(
    community: message.community,
    channel: message.channel,
    author: message.author,
    content: message.content,
    at: message.at.toInt(),
    expiresAt: message.expiresAt.toInt(),
    id: message.id,
    quoteId: message.quoteId,
    quoteAuthor: message.quoteAuthor,
    subject: message.subject,
    emojis: _emojiMap(message.emojis),
    media: message.media.map(MediaAttachment.fromProto).toList(),
    roleMentions: message.roleMentions.map(RoleMention.fromProto).toList(),
  );

  /// fromEvent maps a live [MessageEvent] from the event stream.
  factory Message.fromEvent(MessageEvent event) => Message(
    community: event.community,
    channel: event.channel,
    author: event.author,
    content: event.content,
    at: event.at.toInt(),
    expiresAt: event.expiresAt.toInt(),
    id: event.id,
    quoteId: event.quoteId,
    quoteAuthor: event.quoteAuthor,
    subject: event.subject,
    emojis: _emojiMapFromEvent(event.emojis),
    media: event.media.map(MediaAttachment.fromEventProto).toList(),
    roleMentions: event.roleMentions.map(RoleMention.fromEventProto).toList(),
  );

  final String community;
  final String channel;
  final String author;
  final String content;
  final int at;
  final int expiresAt;
  final String id;

  /// quoteId/quoteAuthor name the message this one inline-quotes (NIP-C7 q
  /// tag): the quoted rumor id and its author. Both are empty for a plain
  /// message.
  final String quoteId;
  final String quoteAuthor;

  /// CORD-03 §3 titled-post subject, empty for an ordinary message.
  final String subject;

  /// NIP-30 custom emojis the message defines for its own content, keyed by
  /// shortcode (the token between colons) to its image URL.
  final Map<String, String> emojis;

  /// NIP-92 `imeta` attachments (Blossom media, possibly encrypted).
  final List<MediaAttachment> media;

  /// CORD-04 §8 role pings that notify the reader, resolved by the engine.
  final List<RoleMention> roleMentions;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(at);

  /// key is used to dedupe the optimistic send result against the same
  /// message arriving on the event stream.
  String get key => id.isNotEmpty ? id : '$author:$at:$content';
}

/// HistoryPage is one page of a channel's stored messages, oldest first.
class HistoryPage {
  const HistoryPage({
    required this.messages,
    required this.more,
    this.keyRotatedAt = 0,
  });

  final List<Message> messages;

  /// more is true when older messages remain before the first one returned.
  final bool more;

  /// keyRotatedAt is the current epoch's rotation time (unix milliseconds), or
  /// 0 when unknown. The timeline inserts a "KEY ROTATED" mark at this point
  /// (CORD-06).
  final int keyRotatedAt;
}

/// OpenChannelPage is the composite channel-open result (RPC_TODO R3): the
/// newest message page plus the channel's thread rows, reaction tallies, pins
/// and roles, in one round-trip. The granular calls stay for incremental
/// refresh.
class OpenChannelPage {
  const OpenChannelPage({
    required this.messages,
    required this.more,
    this.keyRotatedAt = 0,
    this.threadReplies = const <ThreadReply>[],
    this.reactions = const <String, List<Reaction>>{},
    this.pins = const <PinnedMessage>[],
    this.roles = const <Role>[],
  });

  final List<Message> messages;
  final bool more;
  final int keyRotatedAt;
  final List<ThreadReply> threadReplies;
  final Map<String, List<Reaction>> reactions;
  final List<PinnedMessage> pins;
  final List<Role> roles;
}

/// ThreadReply is the Dart-side view of one kind-1111 threaded reply (NIP-22
/// shape). [root] and [parent] are rumor ids; [rootAuthor]/[parentAuthor] feed
/// the P/p tags when replying again.
class ThreadReply {
  const ThreadReply({
    required this.community,
    required this.channel,
    required this.author,
    required this.content,
    required this.at,
    required this.expiresAt,
    required this.id,
    required this.root,
    required this.parent,
    required this.rootAuthor,
    required this.parentAuthor,
    this.quoteId = '',
    this.quoteAuthor = '',
    this.emojis = const <String, String>{},
    this.media = const <MediaAttachment>[],
  });

  factory ThreadReply.fromProto(msgpb.ThreadReply message) => ThreadReply(
    community: message.community,
    channel: message.channel,
    author: message.author,
    content: message.content,
    at: message.at.toInt(),
    expiresAt: message.expiresAt.toInt(),
    id: message.id,
    root: message.root,
    parent: message.parent,
    rootAuthor: message.rootAuthor,
    parentAuthor: message.parentAuthor,
    quoteId: message.quoteId,
    quoteAuthor: message.quoteAuthor,
    emojis: _emojiMap(message.emojis),
    media: message.media.map(MediaAttachment.fromProto).toList(),
  );

  /// fromEvent maps a live [ThreadReplyEvent] from the event stream.
  factory ThreadReply.fromEvent(ThreadReplyEvent event) => ThreadReply(
    community: event.community,
    channel: event.channel,
    author: event.author,
    content: event.content,
    at: event.at.toInt(),
    expiresAt: event.expiresAt.toInt(),
    id: event.id,
    root: event.root,
    parent: event.parent,
    rootAuthor: event.rootAuthor,
    parentAuthor: event.parentAuthor,
    quoteId: event.quoteId,
    quoteAuthor: event.quoteAuthor,
    emojis: _emojiMapFromEvent(event.emojis),
    media: event.media.map(MediaAttachment.fromEventProto).toList(),
  );

  final String community;
  final String channel;
  final String author;
  final String content;
  final int at;
  final int expiresAt;
  final String id;
  final String root;
  final String parent;
  final String rootAuthor;
  final String parentAuthor;

  /// quoteId/quoteAuthor name the message this reply inline-quotes (NIP-C7 q
  /// tag), if any. Both are empty when the reply has no quote.
  final String quoteId;
  final String quoteAuthor;

  /// NIP-30 custom emojis the reply defines for its own content, keyed by
  /// shortcode to its image URL.
  final Map<String, String> emojis;

  /// NIP-92 `imeta` attachments (Blossom media, possibly encrypted).
  final List<MediaAttachment> media;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(at);

  String get key => id.isNotEmpty ? id : '$author:$at:$content';
}

/// ThreadReplyPage is one page of a thread's replies, oldest first.
class ThreadReplyPage {
  const ThreadReplyPage({required this.replies, required this.more});

  final List<ThreadReply> replies;

  /// more is true when older replies remain before the first one returned.
  final bool more;
}

/// ThreadSummary is one root's reply aggregate for the timeline's grouped row.
class ThreadSummary {
  const ThreadSummary({
    required this.root,
    required this.count,
    required this.lastAt,
    required this.lastAuthor,
  });

  factory ThreadSummary.fromProto(msgpb.ThreadSummary message) => ThreadSummary(
    root: message.root,
    count: message.count,
    lastAt: message.lastAt.toInt(),
    lastAuthor: message.lastAuthor,
  );

  final String root;
  final int count;
  final int lastAt;
  final String lastAuthor;
}

/// ThreadSubscription is one followed thread: the root message's breadcrumb the
/// channel list renders and reopens, plus the newest reply millisecond the user
/// has seen (for the unread badge).
class ThreadSubscription {
  const ThreadSubscription({
    required this.community,
    required this.channel,
    required this.root,
    required this.rootAuthor,
    required this.title,
    required this.rootAt,
    required this.readAt,
  });

  factory ThreadSubscription.fromProto(apppb.ThreadSubscription message) =>
      ThreadSubscription(
        community: message.community,
        channel: message.channel,
        root: message.root,
        rootAuthor: message.rootAuthor,
        title: message.title,
        rootAt: message.rootAt.toInt(),
        readAt: message.readAt.toInt(),
      );

  final String community;
  final String channel;
  final String root;
  final String rootAuthor;
  final String title;
  final int rootAt;
  final int readAt;

  apppb.ThreadSubscription toProto() => apppb.ThreadSubscription(
    community: community,
    channel: channel,
    root: root,
    rootAuthor: rootAuthor,
    title: title,
    rootAt: Int64(rootAt),
    readAt: Int64(readAt),
  );

  ThreadSubscription copyWith({int? readAt}) => ThreadSubscription(
    community: community,
    channel: channel,
    root: root,
    rootAuthor: rootAuthor,
    title: title,
    rootAt: rootAt,
    readAt: readAt ?? this.readAt,
  );
}

/// Reaction is one NIP-25 emoji tally on a message: the normalized display key
/// (👍/👎 or an emoji or `:shortcode:`), the NIP-30 image URL for a custom
/// emoji, the distinct reactor count, whether this account reacted (with its own
/// reaction id, used to retract), and the reacting pubkeys.
class Reaction {
  const Reaction({
    required this.key,
    required this.url,
    required this.count,
    required this.mine,
    required this.reactors,
    this.mineId = '',
  });

  factory Reaction.fromProto(msgpb.Reaction reaction) => Reaction(
    key: reaction.key,
    url: reaction.url,
    count: reaction.count,
    mine: reaction.mine,
    reactors: reaction.reactors.toList(),
    mineId: reaction.mineId,
  );

  final String key;
  final String url;
  final int count;
  final bool mine;
  final List<String> reactors;
  final String mineId;
}

/// DmConversation is one NIP-17 direct-message conversation for the Inbox
/// list. [peer] is the other party's pubkey (hex).
class DmConversation {
  const DmConversation({
    required this.peer,
    required this.lastAt,
    required this.lastText,
    required this.unread,
    required this.muted,
    this.request = false,
    this.blocked = false,
  });

  factory DmConversation.fromProto(dmpb.DmConversation c) => DmConversation(
    peer: c.peer,
    lastAt: c.lastAt.toInt(),
    lastText: c.lastText,
    unread: c.unread,
    muted: c.muted,
    request: c.request,
    blocked: c.blocked,
  );

  final String peer;
  final int lastAt;
  final String lastText;
  final bool unread;
  final bool muted;

  /// request is true when the peer has sent messages but this account never
  /// replied (an unknown sender).
  final bool request;

  /// blocked is true when this account has blocked the peer.
  final bool blocked;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(lastAt);
}

/// DmMessage is one decoded direct message.
class DmMessage {
  const DmMessage({
    required this.id,
    required this.peer,
    required this.author,
    required this.content,
    required this.at,
    required this.outgoing,
  });

  factory DmMessage.fromProto(dmpb.DmMessage m) => DmMessage(
    id: m.id,
    peer: m.peer,
    author: m.author,
    content: m.content,
    at: m.at.toInt(),
    outgoing: m.outgoing,
  );

  final String id;
  final String peer;
  final String author;
  final String content;
  final int at;
  final bool outgoing;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(at);

  /// key dedupes the optimistic send result against the same message arriving
  /// on the event stream.
  String get key => id.isNotEmpty ? id : '$author:$at:$content';
}

/// DmPage is one page of a conversation, oldest first.
class DmPage {
  const DmPage({required this.messages, required this.more});

  final List<DmMessage> messages;

  /// more is true when older messages remain before the first one returned.
  final bool more;
}

/// InboxInvite is one invite link the account received in a message, aggregated
/// for the Inbox's Invite rows.
class InboxInvite {
  const InboxInvite({
    required this.link,
    required this.signer,
    required this.relays,
    required this.from,
    required this.at,
    required this.handled,
    this.id = '',
    this.kind = 'link',
  });

  factory InboxInvite.fromProto(inboxpb.InboxInvite invite) => InboxInvite(
    id: invite.id,
    kind: invite.kind,
    link: invite.link,
    signer: invite.signer,
    relays: invite.relays.toList(),
    from: invite.from,
    at: invite.at.toInt(),
    handled: invite.handled,
  );

  /// id is the stable identifier (the link, or the community id for a Direct
  /// Invite). kind is "link" or "direct" (CORD-05 §6).
  final String id;
  final String kind;
  final String link;

  /// signer is the invite bundle's link signer (naddr author), hex.
  final String signer;
  final List<String> relays;

  /// from is the sender who posted the link, hex (empty when unknown).
  final String from;
  final int at;
  final bool handled;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(at);
}

/// InboxMention is one chat message that mentions the account, across
/// communities.
class InboxMention {
  const InboxMention({
    required this.community,
    required this.channel,
    required this.author,
    required this.content,
    required this.at,
    required this.id,
  });

  factory InboxMention.fromProto(inboxpb.InboxMention mention) => InboxMention(
    community: mention.community,
    channel: mention.channel,
    author: mention.author,
    content: mention.content,
    at: mention.at.toInt(),
    id: mention.id,
  );

  final String community;
  final String channel;
  final String author;
  final String content;
  final int at;
  final String id;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(at);
}

/// PinnedMessage is one entry of a channel's CORD-04 §7 Pin List. It carries
/// the original author's words (or their latest bundled edit) verbatim.
class PinnedMessage {
  const PinnedMessage({
    required this.id,
    required this.community,
    required this.channel,
    required this.author,
    required this.content,
    required this.at,
    required this.edited,
    this.emojis = const <String, String>{},
  });

  factory PinnedMessage.fromProto(pinspb.PinnedMessage message) =>
      PinnedMessage(
        id: message.id,
        community: message.community,
        channel: message.channel,
        author: message.author,
        content: message.content,
        at: message.at.toInt(),
        edited: message.edited,
        emojis: _emojiMap(message.emojis),
      );

  final String id;
  final String community;
  final String channel;
  final String author;
  final String content;
  final int at;

  /// edited is true when content reflects the author's later edit.
  final bool edited;

  /// NIP-30 custom emojis the message defines for its own content, keyed by
  /// shortcode to image URL.
  final Map<String, String> emojis;

  DateTime get time => DateTime.fromMillisecondsSinceEpoch(at);
}

/// LastViewRef is the community/channel the shell should restore on launch
/// (GUI-32). Channel is empty when the user last had a community open with no
/// selected channel.
class LastViewRef {
  const LastViewRef({this.community = '', this.channel = ''});

  factory LastViewRef.fromProto(apppb.LastView message) =>
      LastViewRef(community: message.community, channel: message.channel);

  final String community;
  final String channel;
}

/// AppSettings are the persisted app-level preferences.
class AppSettings {
  const AppSettings({
    required this.relays,
    this.inboxRelays = const <String>[],
    this.dmRelays = const <String>[],
    required this.theme,
    this.locale = 'system',
    this.broker = '',
    this.blossomServers = const <String>[],
    this.inviteLinkBase = '',
  });

  factory AppSettings.fromProto(apppb.Settings message) => AppSettings(
    relays: message.relays.toList(),
    inboxRelays: message.inboxRelays.toList(),
    dmRelays: message.dmRelays.toList(),
    theme: message.theme,
    locale: message.locale.isEmpty ? 'system' : message.locale,
    broker: message.broker,
    blossomServers: message.blossomServers.toList(),
    inviteLinkBase: message.inviteLinkBase,
  );

  /// relays is the Outbox (NIP-65 write) relay set: where the app publishes,
  /// and the default for communities that advertise none.
  final List<String> relays;

  /// inboxRelays is the Inbox (NIP-65 read) relay set: where the app reads
  /// general events. Empty falls back to [relays].
  final List<String> inboxRelays;

  /// dmRelays is the DM relay set (NIP-17 kind 10050): where direct messages
  /// are read from. DM reads only from this set. Empty falls back to
  /// [inboxRelays]. The DM plane itself is not implemented yet.
  final List<String> dmRelays;

  final String theme;
  final String locale;

  /// SFU broker origin used to join CORD-07 calls (GUI-35). Empty disables the
  /// Call affordance.
  final String broker;

  /// blossomServers is the ordered set of Blossom servers media uploads go to.
  /// Empty disables attaching media.
  final List<String> blossomServers;

  /// inviteLinkBase is the base URL used to mint shareable invite links
  /// (`<base>/invite/<naddr>#<fragment>`). Empty means the Web build uses the
  /// serving origin and native builds fall back to the bare link.
  final String inviteLinkBase;
}

/// Member is one entry of the folded memberlist.
class Member {
  const Member({
    required this.pubkey,
    required this.present,
    required this.kicked,
    this.roleIds = const <String>[],
    this.groupId = '',
    this.timeoutUntil = 0,
    this.nickname = '',
  });

  factory Member.fromProto(MemberInfo message) => Member(
    pubkey: message.pubkey,
    present: message.present,
    kicked: message.kicked,
    roleIds: message.roleIds.toList(),
    groupId: message.groupId,
    timeoutUntil: message.timeoutUntil.toInt(),
    nickname: message.nickname,
  );

  final String pubkey;
  final bool present;
  final bool kicked;

  /// Role ids (hex) the member holds, ordered by position.
  final List<String> roleIds;

  /// Section id for the member list's role grouping: "owner", the member's most
  /// senior server-role id (hex), or "" for roleless members. Set on a grouped
  /// page so headers follow the engine's section order.
  final String groupId;

  /// CORD-04 §8/§10: live Timeout end (unix seconds, 0 when inactive) and the
  /// community nickname shown for this member.
  final int timeoutUntil;
  final String nickname;

  bool get timedOut => timeoutUntil > 0;

  String get short => shortHex(pubkey);
}

/// MemberPage is one page of the folded memberlist plus the total matching the
/// query and, on a grouped request, the member count of each section, so the
/// member panel can page through a large (100k) community without ever loading
/// it all at once (perf).
class MemberPage {
  const MemberPage({
    required this.members,
    required this.total,
    this.groupCounts = const <String, int>{},
  });

  final List<Member> members;
  final int total;

  /// Total members per section id, for the section headers (empty when the
  /// request was not grouped).
  final Map<String, int> groupCounts;
}

/// Profile is the kind-0 metadata (NIP-01) of one author, as resolved by the
/// engine. Every field is optional.
class Profile {
  const Profile({
    required this.pubkey,
    required this.name,
    required this.displayName,
    required this.about,
    required this.picture,
    required this.nip05,
    this.bot = false,
  });

  factory Profile.fromProto(ProfileInfo message) => Profile(
    pubkey: message.pubkey,
    name: message.name,
    displayName: message.displayName,
    about: message.about,
    picture: message.picture,
    nip05: message.nip05,
    bot: message.bot,
  );

  final String pubkey;
  final String name;
  final String displayName;
  final String about;
  final String picture;
  final String nip05;

  /// NIP-24 "bot": the author self-identifies as an automated account.
  final bool bot;

  /// label prefers the display name, then the name, then an empty string.
  String get label => displayName.isNotEmpty ? displayName : name;
}

/// Role is one CORD-04 permission bundle.
class Role {
  const Role({
    required this.id,
    required this.name,
    required this.permissions,
    required this.position,
    required this.color,
    required this.scopeServer,
    required this.scopeChannel,
    this.rank = '',
    this.display = false,
    this.mentionable = false,
    this.deleted = false,
  });

  factory Role.fromProto(RoleInfo message) => Role(
    id: message.id,
    name: message.name,
    permissions: message.permissions.toInt(),
    position: message.position,
    color: message.color,
    scopeServer: message.scopeServer,
    scopeChannel: message.scopeChannel,
    rank: message.rank,
    display: message.display,
    mentionable: message.mentionable,
    deleted: message.deleted,
  );

  final String id;
  final String name;
  final int permissions;
  final int position;
  final int color;
  final bool scopeServer;
  final String scopeChannel;
  // Roles v2 (CORD-04 §2): rank orders authority (lower is higher).
  final String rank;
  final bool display;
  final bool mentionable;
  final bool deleted;
}

/// ChannelOverwrite is one CORD-04 §8 (vsk 14) per-channel override.
/// kind is "everyone", "role", or "member"; target is empty for everyone.
class ChannelOverwrite {
  const ChannelOverwrite({
    required this.kind,
    required this.target,
    required this.allow,
    required this.deny,
  });

  factory ChannelOverwrite.fromProto(ChannelOverwriteInfo message) =>
      ChannelOverwrite(
        kind: message.kind,
        target: message.target,
        allow: message.allow.toInt(),
        deny: message.deny.toInt(),
      );

  final String kind;
  final String target;
  final int allow;
  final int deny;
}

/// OverwriteScope groups the vsk 14 overwrites at one Channel or Category
/// scope, as returned by the role-centric access editor's query.
class OverwriteScope {
  const OverwriteScope({required this.scope, required this.overwrites});

  factory OverwriteScope.fromProto(ChannelOverwriteScope message) =>
      OverwriteScope(
        scope: message.scope,
        overwrites: message.overwrites.map(ChannelOverwrite.fromProto).toList(),
      );

  final String scope;
  final List<ChannelOverwrite> overwrites;
}

/// CommunityPermissions is the active account's effective server-wide standing
/// in a community. The engine still re-checks every write; this only lets the
/// UI avoid offering actions that would be rejected.
class CommunityPermissions {
  const CommunityPermissions({
    required this.permissions,
    required this.owner,
    this.rolesV2 = false,
  });

  factory CommunityPermissions.fromProto(PermissionsResponse message) =>
      CommunityPermissions(
        permissions: message.permissions.toInt(),
        owner: message.owner,
        rolesV2: message.rolesV2,
      );

  final int permissions;
  final bool owner;

  /// rolesV2 reports whether per-channel differences come from vsk 14
  /// overwrites rather than legacy channel-scoped roles (CORD-04 §2).
  final bool rolesV2;

  bool has(int bit) => owner || permissions & bit == bit;
}

/// HeldPost is a chat rumor the CORD-03 §1 Writers gate is holding: it will be
/// re-judged (shown or taken back) when the ledger changes.
class HeldPost {
  const HeldPost({
    required this.author,
    required this.content,
    required this.at,
    required this.id,
  });

  factory HeldPost.fromProto(HeldPostInfo message) => HeldPost(
    author: message.author,
    content: message.content,
    at: message.at.toInt(),
    id: message.id,
  );

  final String author;
  final String content;
  final int at;
  final String id;
}

/// WriterInfo is one entry of a channel's CORD-03 §1 Writers ledger.
class WriterEntry {
  const WriterEntry({
    required this.writer,
    required this.by,
    required this.epoch,
    required this.at,
    required this.kind,
    required this.stopped,
  });

  factory WriterEntry.fromProto(WriterInfo message) => WriterEntry(
    writer: message.writer,
    by: message.by,
    epoch: message.epoch.toInt(),
    at: message.at.toInt(),
    kind: message.kind,
    stopped: message.stopped,
  );

  final String writer;
  final String by;
  final int epoch;
  final int at;
  final String kind;
  final String stopped;
}

/// SyncResult reports one differential sync pass.
class SyncResult {
  const SyncResult({required this.stored, required this.cursor});

  factory SyncResult.fromProto(SyncResponse message) => SyncResult(
    stored: message.stored.toInt(),
    cursor: message.cursor.toInt(),
  );

  final int stored;
  final int cursor;
}

/// RelayState is one relay's live connection state, as reported by the engine.
class RelayState {
  const RelayState({
    required this.url,
    required this.connected,
    this.cooldownUntil = 0,
  });

  factory RelayState.fromProto(RelayStatus message) => RelayState(
    url: message.url,
    connected: message.connected,
    cooldownUntil: message.cooldownUntil.toInt(),
  );

  final String url;
  final bool connected;

  /// Unix seconds until which the pool skips this relay after a connect
  /// failure, or 0 when it is not cooling down.
  final int cooldownUntil;
}

/// SyncStatus is the engine's connectivity snapshot: how many live events
/// were dropped (a slow consumer), which communities have a Run loop, and the
/// connection state of each relay.
class SyncStatus {
  const SyncStatus({
    required this.droppedEvents,
    required this.running,
    this.relays = const <RelayState>[],
  });

  factory SyncStatus.fromProto(StatusResponse message) => SyncStatus(
    droppedEvents: message.droppedEvents.toInt(),
    running: {
      for (final community in message.communities)
        community.community: community.running,
    },
    relays: message.relays
        .map((message) => RelayState.fromProto(message))
        .toList(),
  );

  final int droppedEvents;
  final Map<String, bool> running;
  final List<RelayState> relays;

  bool isRunning(String community) => running[community] ?? false;

  /// online is true when the pool holds at least one live relay connection.
  /// With no relays configured it is false: there is nothing to reach.
  bool get online => relays.any((relay) => relay.connected);

  int get connectedRelays => relays.where((relay) => relay.connected).length;

  /// retryAt is the earliest moment a cooled-down relay is dialled again, or
  /// null when none of them is cooling down (or all are connected). The offline
  /// banner turns it into a countdown so the wait explains itself.
  DateTime? retryAt({DateTime? now}) {
    final at = now ?? DateTime.now();
    DateTime? earliest;
    for (final relay in relays) {
      if (relay.connected || relay.cooldownUntil <= 0) continue;
      final until = DateTime.fromMillisecondsSinceEpoch(
        relay.cooldownUntil * 1000,
      );
      if (!until.isAfter(at)) continue;
      if (earliest == null || until.isBefore(earliest)) earliest = until;
    }
    return earliest;
  }
}

/// Presence is one CORD-07 call presence announcement for a channel.
class Presence {
  const Presence({
    required this.author,
    required this.joined,
    required this.identity,
    required this.broker,
    required this.verified,
    this.community = '',
    this.channel = '',
    this.transport = '',
    this.endpoint = '',
    this.relay = '',
    this.otherTransport = false,
  });

  factory Presence.fromProto(PresenceEvent message) => Presence(
    community: message.community,
    channel: message.channel,
    author: message.author,
    joined: message.joined,
    identity: message.identity,
    broker: message.broker,
    verified: message.verified,
    transport: message.transport,
    endpoint: message.endpoint,
    relay: message.relay,
    otherTransport: message.otherTransport,
  );

  /// The community and channel the presence announcement belongs to, so a view
  /// listening to a shared stream can filter for its own call.
  final String community;
  final String channel;

  final String author;
  final bool joined;
  final String identity;
  final String broker;
  final bool verified;
  // CORD-07 §4: a peer-to-peer call presence. OtherTransport means this client
  // cannot join that call (no iroh support), so the UI shows it as informational.
  final String transport;
  final String endpoint;
  final String relay;
  final bool otherTransport;

  String get short => shortHex(author);
}

/// Rendezvous is the broker convergence decision for a call.
class Rendezvous {
  const Rendezvous({required this.target, required this.migrate});

  factory Rendezvous.fromProto(RendezvousResponse message) =>
      Rendezvous(target: message.target, migrate: message.migrate);

  final String target;
  final bool migrate;
}

/// BrokerGrant is a signed NIP-98 grant plus the URL the frontend fetches the
/// SFU token from. The signing key never leaves the engine.
class BrokerGrant {
  const BrokerGrant({
    required this.room,
    required this.url,
    required this.authorization,
  });

  factory BrokerGrant.fromProto(BrokerGrantResponse message) => BrokerGrant(
    room: message.room,
    url: message.url,
    authorization: message.authorization,
  );

  final String room;
  final String url;
  final String authorization;
}

/// BrokerToken is the SFU token response the broker returns for a grant: the
/// broker-assigned identity, the LiveKit token, and the SFU websocket URL.
class BrokerToken {
  const BrokerToken({
    required this.identity,
    required this.token,
    required this.url,
  });

  final String identity;
  final String token;
  final String url;
}

/// CallParticipant is one rendered participant of a channel's call.
class CallParticipant {
  const CallParticipant({
    required this.author,
    required this.identity,
    required this.broker,
    required this.at,
    required this.verified,
    this.transport = '',
    this.endpoint = '',
    this.relay = '',
    this.otherTransport = false,
  });

  factory CallParticipant.fromProto(Participant message) => CallParticipant(
    author: message.author,
    identity: message.identity,
    broker: message.broker,
    at: message.at.toInt(),
    verified: message.verified,
    transport: message.transport,
    endpoint: message.endpoint,
    relay: message.relay,
    otherTransport: message.otherTransport,
  );

  final String author;
  final String identity;
  final String broker;
  final int at;
  final bool verified;
  final String transport;
  final String endpoint;
  final String relay;
  final bool otherTransport;

  String get short => shortHex(author);
}

/// DirectiveState is the standing CORD-07 §7 moderation state on one call
/// participant, as resolved by the engine from live directives.
class DirectiveState {
  const DirectiveState({
    required this.muted,
    required this.deafened,
    required this.moveTo,
    required this.disconnect,
  });

  factory DirectiveState.fromProto(DirectiveStateResponse message) =>
      DirectiveState(
        muted: message.muted,
        deafened: message.deafened,
        moveTo: message.moveTo,
        disconnect: message.disconnect,
      );

  final bool muted;
  final bool deafened;
  final String moveTo;
  final bool disconnect;
}

/// Invite is a freshly created invite link.
class Invite {
  const Invite({
    required this.link,
    required this.locator,
    required this.fragment,
    required this.signer,
  });

  factory Invite.fromProto(CreateInviteResponse message) => Invite(
    link: message.link,
    locator: message.locator,
    fragment: message.fragment,
    signer: message.signer,
  );

  final String link;
  final String locator;
  final String fragment;
  final String signer;

  /// withBase renders the shareable URL form
  /// `<base>/invite/<naddr>#<fragment>`. An empty [base] (native without a
  /// configured base) keeps the bare `naddr#fragment` form the resolver also
  /// accepts.
  ///
  /// The base is parsed and rebuilt from scheme/host/port/path only: a raw
  /// string concatenation would preserve a stray `?` or `#` (for example from
  /// `Uri.replace(query: '', fragment: '')`), and the first `#` in the resulting
  /// URL would swallow the `/invite/` path.
  Invite withBase(String base) {
    if (locator.isEmpty || fragment.isEmpty) return this;
    final parsed = Uri.tryParse(base.trim());
    if (parsed == null ||
        parsed.host.isEmpty ||
        (parsed.scheme != 'http' && parsed.scheme != 'https')) {
      return this;
    }
    final clean = Uri(
      scheme: parsed.scheme,
      userInfo: parsed.userInfo,
      host: parsed.host,
      port: parsed.hasPort ? parsed.port : null,
      path: parsed.path,
    );
    final root = clean.toString().replaceFirst(RegExp(r'/+$'), '');
    return Invite(
      link: '$root/invite/$locator#$fragment',
      locator: locator,
      fragment: fragment,
      signer: signer,
    );
  }
}

/// ReferenceKind is the type of a message reference preview (GUI-58).
enum ReferenceKind { unknown, invite, profile, event, emojiSet }

/// ReferencePreview is a link preview for a Nostr reference found in a chat
/// message: an invite link (`<origin>/invite/naddr1...#fragment`), a bare
/// `naddr1...` (optionally inside a web URL or after `nostr:`), or an emoji
/// pack set (kind 30030). The engine only fetches when the reference carries
/// relay hints, so an unknown/unsupported reference comes back as
/// [ReferenceKind.unknown] and must not be shown.
class ReferencePreview {
  const ReferencePreview({
    required this.kind,
    required this.title,
    required this.subtitle,
    required this.author,
    required this.eventKind,
    required this.community,
    required this.icon,
    required this.expiresAt,
    required this.channelCount,
    this.emojis = const <String, String>{},
    this.emojiSetAddress = '',
    this.naddr = '',
    this.error = '',
  });

  factory ReferencePreview.fromProto(ReferenceCard message) => ReferencePreview(
    kind: switch (message.kind) {
      ReferenceCard_Kind.INVITE => ReferenceKind.invite,
      ReferenceCard_Kind.PROFILE => ReferenceKind.profile,
      ReferenceCard_Kind.EMOJI_SET => ReferenceKind.emojiSet,
      ReferenceCard_Kind.EVENT => ReferenceKind.event,
      _ => ReferenceKind.unknown,
    },
    title: message.title,
    subtitle: message.subtitle,
    author: message.author,
    eventKind: message.eventKind.toInt(),
    community: message.community,
    icon: message.iconUrl.isEmpty
        ? null
        : MediaRef(
            url: message.iconUrl,
            key: message.iconKey,
            nonce: message.iconNonce,
            hash: message.iconHash,
          ),
    expiresAt: message.expiresAt.toInt(),
    channelCount: message.channelCount.toInt(),
    emojis: _emojiMap(message.emojis),
    emojiSetAddress: message.emojiSetAddress,
    naddr: message.naddr,
    error: message.error,
  );

  final ReferenceKind kind;
  final String title;
  final String subtitle;
  final String author;
  final int eventKind;
  final String community;
  final MediaRef? icon;
  final int expiresAt;
  final int channelCount;

  /// NIP-30 definitions an [ReferenceKind.emojiSet] pack previews, keyed by
  /// shortcode to image URL.
  final Map<String, String> emojis;

  /// Canonical `30030:<pubkey>:<d>` coordinate of an emoji pack.
  final String emojiSetAddress;

  /// The pack's bare naddr (carrying relay hints), used by the favorite toggle.
  final String naddr;

  /// error explains why an invite preview could not be opened (expired,
  /// revoked, unreachable, ...). Empty on a successful card. Chat treats an
  /// error card as empty; the URL-route dialog shows the reason and offers a
  /// join anyway.
  final String error;

  /// isEmpty is true when there is nothing to render.
  bool get isEmpty => kind == ReferenceKind.unknown || error.isNotEmpty;
}

/// DiscoveredCommunity is one public community listing from Armada's Discover
/// directory: a kind-3314 announcement carrying an invite link, with the link's
/// encrypted bundle resolved so the card can show the community's metadata.
class DiscoveredCommunity {
  const DiscoveredCommunity({
    required this.link,
    required this.linkSigner,
    required this.inviter,
    required this.eventId,
    required this.createdAt,
    required this.resolved,
    required this.error,
    required this.removed,
    required this.community,
    required this.name,
    required this.description,
    required this.icon,
    required this.banner,
    required this.relays,
    required this.owner,
    required this.channelCount,
    required this.expiresAt,
  });

  factory DiscoveredCommunity.fromProto(DiscoverCommunity message) =>
      DiscoveredCommunity(
        link: message.link,
        linkSigner: message.linkSigner,
        inviter: message.inviter,
        eventId: message.eventId,
        createdAt: message.createdAt.toInt(),
        resolved: message.resolved,
        error: message.error,
        removed: message.removed,
        community: message.community,
        name: message.name,
        description: message.description,
        icon: message.iconUrl.isEmpty
            ? null
            : MediaRef(
                url: message.iconUrl,
                key: message.iconKey,
                nonce: message.iconNonce,
                hash: message.iconHash,
              ),
        banner: message.bannerUrl.isEmpty
            ? null
            : MediaRef(
                url: message.bannerUrl,
                key: message.bannerKey,
                nonce: message.bannerNonce,
                hash: message.bannerHash,
              ),
        relays: message.relays.toList(),
        owner: message.owner,
        channelCount: message.channelCount.toInt(),
        expiresAt: message.expiresAt.toInt(),
      );

  /// The shareable invite link carried by the announcement; passed to Join.
  final String link;

  /// The bundle coordinate's author (hex), the de-duplication key.
  final String linkSigner;

  /// The announcement author (hex): the account that shared the listing.
  final String inviter;

  final String eventId;
  final int createdAt;

  /// Whether the encrypted bundle was resolved. When false the card falls back
  /// to the link and [error] explains why.
  final bool resolved;
  final String error;

  /// removed marks a revoked link: the card must be dropped from the list.
  final bool removed;

  /// Resolved bundle fields (meaningful when [resolved]).
  final String community;
  final String name;
  final String description;
  final MediaRef? icon;
  final MediaRef? banner;
  final List<String> relays;
  final String owner;
  final int channelCount;
  final int expiresAt;

  String get displayName {
    if (name.isNotEmpty) return name;
    if (community.isNotEmpty) return shortHex(community);
    return linkSigner.isNotEmpty ? shortHex(linkSigner) : link;
  }
}

/// DiscoverUpdate is one item on the Discover stream: a listing, or the page
/// terminator carrying the cursor for the next, older page.
sealed class DiscoverUpdate {
  const DiscoverUpdate();
}

/// DiscoverListing is one resolved (or dropped) community.
class DiscoverListing extends DiscoverUpdate {
  const DiscoverListing(this.community);
  final DiscoveredCommunity community;
}

/// DiscoverPageEnd ends a page: [nextCursor] is the `until` for the next,
/// older page, or 0 when the last page is reached.
class DiscoverPageEnd extends DiscoverUpdate {
  const DiscoverPageEnd(this.nextCursor);
  final int nextCursor;
}

/// _discoverUpdate maps a wire stream item to its Dart update.
DiscoverUpdate _discoverUpdate(DiscoverEvent event) => switch (event
    .whichEvent()) {
  DiscoverEvent_Event.community => DiscoverListing(
    DiscoveredCommunity.fromProto(event.community),
  ),
  DiscoverEvent_Event.nextCursor => DiscoverPageEnd(event.nextCursor.toInt()),
  DiscoverEvent_Event.notSet => const DiscoverPageEnd(0),
};

/// _emojiMap folds a history wire list of NIP-30 custom emoji definitions into
/// a shortcode-to-URL map for inline rendering; the first definition wins.
Map<String, String> _emojiMap(Iterable<Emoji> emojis) =>
    _emojiMapFromPairs(emojis.map((e) => (shortcode: e.shortcode, url: e.url)));

/// _emojiMapFromEvent is [_emojiMap] for the live-event wire shape
/// (`EventEmoji`), which is a separate generated type.
Map<String, String> _emojiMapFromEvent(Iterable<EventEmoji> emojis) =>
    _emojiMapFromPairs(emojis.map((e) => (shortcode: e.shortcode, url: e.url)));

Map<String, String> _emojiMapFromPairs(
  Iterable<({String shortcode, String url})> emojis,
) {
  final map = <String, String>{};
  for (final emoji in emojis) {
    map.putIfAbsent(emoji.shortcode, () => emoji.url);
  }
  return map;
}

/// shortHex renders the first 12 characters of an id or pubkey.
String shortHex(String hex) =>
    hex.length > 12 ? '${hex.substring(0, 12)}…' : hex;

/// _readTimeout bounds the unary reads that drive a loading spinner. The engine
/// folds stored history on first access, which can be slow; without a bound a
/// stalled worker would leave the UI spinning forever (GUI-27). On timeout the
/// caller can show an error and retry instead.
const Duration _readTimeout = Duration(seconds: 30);

/// _uploadTimeout bounds a Blossom upload; larger than a read because a banner
/// or video can be several megabytes over a slow link.
const Duration _uploadTimeout = Duration(minutes: 3);

/// _profileBatchSize caps how many authors one GetProfiles RPC carries. A relay
/// filter with thousands of authors is rejected or truncated by many relays,
/// and the engine verifies each returned kind-0 event's signature on the single
/// Web worker, so large batches stall the UI (perf). One page of a member list
/// fits comfortably in a single batch.
const int _profileBatchSize = 100;

/// ConcordApi is the thin repository over the generated godash clients. All
/// protocol work happens in the Go engine; this only shapes calls and caches
/// the account list the UI needs.
class ConcordApi {
  ConcordApi({this.relays = defaultRelays});

  final List<String> relays;

  // Lazy so a test double can subclass ConcordApi without constructing the
  // godash transport (which requires a configured Bridge).
  late final AppRpcClient _app = AppRpcClient();
  late final AccountRpcClient _account = AccountRpcClient();
  late final CommunityRpcClient _community = CommunityRpcClient();
  late final ChannelRpcClient _channel = ChannelRpcClient();
  late final MessageRpcClient _message = MessageRpcClient();
  late final PinsRpcClient _pins = PinsRpcClient();
  late final EventRpcClient _event = EventRpcClient();
  late final AdminRpcClient _admin = AdminRpcClient();
  late final InviteRpcClient _invite = InviteRpcClient();
  late final SyncRpcClient _sync = SyncRpcClient();
  late final VoiceRpcClient _voice = VoiceRpcClient();
  late final ProfileRpcClient _profile = ProfileRpcClient();
  late final ReferenceRpcClient _reference = ReferenceRpcClient();
  late final DiscoverRpcClient _discover = DiscoverRpcClient();
  late final DmRpcClient _dm = DmRpcClient();
  late final InboxRpcClient _inbox = InboxRpcClient();
  late final EmojiRpcClient _emoji = EmojiRpcClient();

  List<String> accounts = const <String>[];
  String activeAccount = '';
  AppSettings settings = const AppSettings(
    relays: defaultRelays,
    theme: 'system',
  );

  // _emojiFavorites caches the account's NIP-51 emoji list for the composer. It
  // is fetched lazily on the first `:shortcode:` query (or send), so a session
  // that never uses custom emoji pays no relay round-trip.
  List<EmojiFavorite>? _emojiFavorites;
  Future<List<EmojiFavorite>>? _emojiFavoritesFuture;
  String _emojiFavoritesAccount = '';
  int _emojiFavoritesGeneration = 0;
  List<EmojiPack>? _emojiPacks;

  /// emojiFavoriteSets is the canonical `30030:<pubkey>:<d>` set of packs in
  /// the account's NIP-51 emoji list. It backs the star on a pack preview and
  /// is refreshed by [emojiFavorites].
  Set<String> emojiFavoriteSets = <String>{};

  /// emojiFavoritesRevision bumps when a pack favorite is toggled, so every
  /// mounted preview of that pack can repaint its star.
  final ValueNotifier<int> emojiFavoritesRevision = ValueNotifier<int>(0);

  /// emojiFavorites returns the custom emojis the account favorited in any
  /// Nostr client: its NIP-51 kind-10030 list plus the kind-30030 sets it
  /// references, flattened in list order. The result is cached for the active
  /// account; pass [refresh] to re-read the list from relays. Concurrent
  /// callers share one in-flight lookup, so many pack cards do not fan out.
  Future<List<EmojiFavorite>> emojiFavorites({bool refresh = false}) {
    final account = activeAccount;
    if (!refresh &&
        _emojiFavorites != null &&
        _emojiFavoritesAccount == account) {
      return Future<List<EmojiFavorite>>.value(_emojiFavorites!);
    }
    if (!refresh &&
        _emojiFavoritesFuture != null &&
        _emojiFavoritesAccount == account) {
      return _emojiFavoritesFuture!;
    }
    _emojiFavoritesAccount = account;
    final future = _fetchEmojiFavorites(account, _emojiFavoritesGeneration);
    _emojiFavoritesFuture = future;
    return future.whenComplete(() {
      if (identical(_emojiFavoritesFuture, future)) {
        _emojiFavoritesFuture = null;
      }
    });
  }

  Future<List<EmojiFavorite>> _fetchEmojiFavorites(
    String account,
    int generation,
  ) async {
    final response = await _emoji
        .listEmojiFavorites(emojipb.ListEmojiFavoritesRequest(account: account))
        .timeout(_readTimeout);
    // Map each set-defined shortcode to its pack title so a suggestion can show
    // where an emoji came from. The flattened list still decides order.
    final packTitles = <String, String>{};
    for (final set in response.sets) {
      final title = set.title.isEmpty ? set.identifier : set.title;
      for (final emoji in set.emojis) {
        packTitles.putIfAbsent(emoji.shortcode, () => title);
      }
    }
    final favorites = <EmojiFavorite>[
      for (final emoji in response.emojis)
        EmojiFavorite(
          shortcode: emoji.shortcode,
          url: emoji.url,
          pack: packTitles[emoji.shortcode] ?? '',
        ),
    ];
    final packs = <EmojiPack>[];
    final setShortcodes = <String>{};
    for (final set in response.sets) {
      final title = set.title.isEmpty ? set.identifier : set.title;
      final emojis = <EmojiFavorite>[
        for (final emoji in set.emojis)
          EmojiFavorite(
            shortcode: emoji.shortcode,
            url: emoji.url,
            pack: title,
          ),
      ];
      if (emojis.isEmpty) continue;
      setShortcodes.addAll(emojis.map((emoji) => emoji.shortcode));
      packs.add(
        EmojiPack(
          title: title,
          emojis: emojis,
          address: '30030:${set.author}:${set.identifier}',
        ),
      );
    }
    final unpacked = <EmojiFavorite>[
      for (final emoji in favorites)
        if (!setShortcodes.contains(emoji.shortcode))
          EmojiFavorite(shortcode: emoji.shortcode, url: emoji.url),
    ];
    if (unpacked.isNotEmpty) {
      packs.add(EmojiPack(title: '', emojis: unpacked));
    }
    if (generation == _emojiFavoritesGeneration) {
      _emojiFavorites = favorites;
      _emojiPacks = packs;
      emojiFavoriteSets = response.addresses.toSet();
      _emojiFavoritesAccount = account;
    }
    return favorites;
  }

  /// emojiPacks returns the favorite custom emojis grouped for a picker: one
  /// entry per NIP-51 kind-30030 set in list order, followed by the list-level
  /// emojis that belong to no set. It shares [emojiFavorites]' relay lookup and
  /// cache, so opening the picker costs no extra round-trip after the composer
  /// has already resolved favorites.
  Future<List<EmojiPack>> emojiPacks({bool refresh = false}) async {
    if (!refresh &&
        _emojiPacks != null &&
        _emojiFavoritesAccount == activeAccount) {
      return _emojiPacks!;
    }
    await emojiFavorites(refresh: refresh);
    return _emojiPacks ?? const <EmojiPack>[];
  }

  /// setEmojiPackFavorite adds or removes a kind-30030 pack from the account's
  /// NIP-51 emoji list. [naddr] is the pack's NIP-19 coordinate (it carries the
  /// relay hints stored on the `a` tag); [address] is its canonical coordinate,
  /// used when the engine response omits it. Returns the effective state.
  Future<bool> setEmojiPackFavorite({
    required String naddr,
    required bool favorite,
    String address = '',
    String account = '',
  }) async {
    final response = await _emoji
        .setPackFavorite(
          emojipb.SetEmojiPackFavoriteRequest(
            account: account,
            naddr: naddr,
            favorite: favorite,
          ),
        )
        .timeout(_readTimeout);
    final changed = response.address.isEmpty ? address : response.address;
    if (changed.isNotEmpty) {
      if (response.favorite) {
        emojiFavoriteSets.add(changed);
      } else {
        emojiFavoriteSets.remove(changed);
      }
    }
    // The flat suggestion list (and the pack membership shown there) is stale
    // after the toggle; refetch it on the next use. A lookup already in flight
    // must not overwrite the new state.
    _emojiFavoritesGeneration++;
    _emojiFavoritesFuture = null;
    _emojiFavorites = null;
    _emojiPacks = null;
    _emojiFavoritesAccount = '';
    emojiFavoritesRevision.value++;
    return response.favorite;
  }

  /// usedEmojiFavorites returns the favorite definitions whose `:shortcode:`
  /// appears in [text], ready to pass to [sendMessage]/[sendThreadReply]. A
  /// failed favorites lookup is advisory: the message still sends, just without
  /// custom emoji tags.
  Future<List<EmojiFavorite>> usedEmojiFavorites(String text) async {
    if (!text.contains(':')) return const <EmojiFavorite>[];
    try {
      return usedCustomEmojis(text, await emojiFavorites());
    } catch (_) {
      return const <EmojiFavorite>[];
    }
  }

  /// lastView is the community/channel the shell restores on launch (GUI-32).
  LastViewRef lastView = const LastViewRef();

  /// categoriesByCommunity is the vsk 15 sidebar groups returned by the latest
  /// channel list for each community. The channel repository owns the fetch;
  /// this map only keeps the companion list alongside it.
  Map<String, List<Category>> categoriesByCommunity = <String, List<Category>>{};

  /// categoriesFor returns the last known Categories for [community]; empty
  /// until its channel list has been loaded once.
  List<Category> categoriesFor(String community) =>
      List<Category>.unmodifiable(categoriesByCommunity[community] ?? const <Category>[]);

  /// readMarkers maps "community/channel" to the newest message millisecond
  /// timestamp the user has seen, for unread badges.
  Map<String, int> readMarkers = <String, int>{};

  /// threadSubscriptions is the followed-thread set, keyed by
  /// "community/channel/root". Loaded at initialize and kept in step locally.
  Map<String, ThreadSubscription> threadSubscriptions =
      <String, ThreadSubscription>{};

  /// persistThreadSubscriptions is false in test doubles, which keep the
  /// followed-thread set in memory without the engine RPC.
  bool persistThreadSubscriptions = true;

  // _threadSubsListeners are notified whenever the followed-thread set changes,
  /// so the channel list can rebuild without polling.
  final List<void Function()> _threadSubsListeners = <void Function()>[];

  /// addThreadSubsListener registers [listener] for followed-thread changes.
  void addThreadSubsListener(void Function() listener) =>
      _threadSubsListeners.add(listener);

  /// removeThreadSubsListener drops a previously registered [listener].
  void removeThreadSubsListener(void Function() listener) =>
      _threadSubsListeners.remove(listener);

  void _notifyThreadSubs() {
    for (final listener in List<void Function()>.of(_threadSubsListeners)) {
      listener();
    }
  }

  Future<void> initialize() async {
    final response = await _app.initialize(
      apppb.InitializeRequest(relays: relays),
    );
    accounts = response.accounts.toList();
    activeAccount = response.activeAccount;
    settings = AppSettings.fromProto(response.settings);
    lastView = LastViewRef.fromProto(response.lastView);
    readMarkers = <String, int>{
      for (final marker in response.readMarkers)
        _readMarkerKey(marker.community, marker.channel): marker.at.toInt(),
    };
    threadSubscriptions = <String, ThreadSubscription>{
      for (final sub in response.threadSubscriptions)
        _threadSubKey(sub.community, sub.channel, sub.root):
            ThreadSubscription.fromProto(sub),
    };
    Logger.root.info(
      'concord gui: initialized (${accounts.length} account(s), '
      '${relays.length} relay(s))',
    );
  }

  static String _readMarkerKey(String community, String channel) =>
      '$community/$channel';

  /// readMarker returns the newest millisecond timestamp the user has seen in
  /// one channel, or 0 when never opened.
  int readMarker(String community, String channel) =>
      readMarkers[_readMarkerKey(community, channel)] ?? 0;

  /// setReadMarker advances the persisted read marker for one channel. It is
  /// a no-op when the marker would move backward.
  Future<void> setReadMarker({
    required String community,
    required String channel,
    required int at,
  }) async {
    final key = _readMarkerKey(community, channel);
    final previous = readMarkers[key] ?? 0;
    if (at <= previous) return;
    readMarkers[key] = at;
    try {
      await _app.setReadMarker(
        apppb.SetReadMarkerRequest(
          community: community,
          channel: channel,
          at: Int64(at),
        ),
      );
    } catch (error) {
      // Roll back the optimistic advance on a failed persist: leaving the local
      // marker ahead of the store would wrongly clear unread badges now only for
      // them to reappear on the next launch.
      if ((readMarkers[key] ?? 0) == at) readMarkers[key] = previous;
      rethrow;
    }
  }

  /// setLastView records the community/channel the user now has open, so the
  /// shell can restore it on the next launch (GUI-32).
  Future<void> setLastView({
    required String community,
    String channel = '',
  }) async {
    lastView = LastViewRef(community: community, channel: channel);
    await _app.setLastView(
      apppb.SetLastViewRequest(
        lastView: apppb.LastView(community: community, channel: channel),
      ),
    );
  }

  static String _threadSubKey(String community, String channel, String root) =>
      '$community/$channel/$root';

  /// threadSubscription returns the followed thread, or null when not followed.
  ThreadSubscription? threadSubscription(
    String community,
    String channel,
    String root,
  ) => threadSubscriptions[_threadSubKey(community, channel, root)];

  /// isThreadSubscribed reports whether this account follows [root].
  bool isThreadSubscribed(String community, String channel, String root) =>
      threadSubscriptions.containsKey(_threadSubKey(community, channel, root));

  /// threadSubscriptionsFor returns the community's followed threads.
  List<ThreadSubscription> threadSubscriptionsFor(String community) =>
      threadSubscriptions.values
          .where((sub) => sub.community == community)
          .toList();

  /// subscribeThread follows a thread and persists its breadcrumb. An existing
  /// read marker is preserved when [sub] does not carry one.
  Future<void> subscribeThread(ThreadSubscription sub) async {
    final key = _threadSubKey(sub.community, sub.channel, sub.root);
    final existing = threadSubscriptions[key];
    final merged = sub.readAt == 0 && existing != null
        ? sub.copyWith(readAt: existing.readAt)
        : sub;
    threadSubscriptions[key] = merged;
    _notifyThreadSubs();
    if (!persistThreadSubscriptions) return;
    await _app.subscribeThread(
      apppb.SubscribeThreadRequest(subscription: merged.toProto()),
    );
  }

  /// unsubscribeThread stops following a thread.
  Future<void> unsubscribeThread({
    required String community,
    required String channel,
    required String root,
  }) async {
    threadSubscriptions.remove(_threadSubKey(community, channel, root));
    _notifyThreadSubs();
    if (!persistThreadSubscriptions) return;
    await _app.unsubscribeThread(
      apppb.UnsubscribeThreadRequest(
        community: community,
        channel: channel,
        root: root,
      ),
    );
  }

  /// setThreadReadMarker advances a followed thread's read marker. It is a
  /// no-op for an unfollowed thread or when the marker would move backward.
  Future<void> setThreadReadMarker({
    required String community,
    required String channel,
    required String root,
    required int at,
  }) async {
    final key = _threadSubKey(community, channel, root);
    final existing = threadSubscriptions[key];
    if (existing == null || at <= existing.readAt) return;
    threadSubscriptions[key] = existing.copyWith(readAt: at);
    _notifyThreadSubs();
    if (!persistThreadSubscriptions) return;
    try {
      await _app.setThreadReadMarker(
        apppb.SetThreadReadMarkerRequest(
          community: community,
          channel: channel,
          root: root,
          at: Int64(at),
        ),
      );
    } catch (_) {
      // Advisory: a failed persist re-advances on the next open.
    }
  }

  Future<String> generateIdentity() async {
    final response = await _account.generateIdentity(GenerateIdentityRequest());
    await _refreshAccounts();
    return response.pubkey;
  }

  Future<String> importSecret(String secret) async {
    final response = await _account.importSecret(
      ImportSecretRequest(secret: secret.trim()),
    );
    await _refreshAccounts();
    return response.pubkey;
  }

  /// isActiveAccount reports whether [pubkey] is the account the GUI is
  /// currently showing. NIP-07 login of the active account is a no-op that
  /// would otherwise clear the UI caches without remounting the shell, leaving
  /// the community rail empty until a full reload.
  bool isActiveAccount(String pubkey) =>
      pubkey.trim().toLowerCase() == activeAccount.trim().toLowerCase();

  /// loginNip07 registers a web account backed by a browser extension. The
  /// extension's pubkey is all that crosses the boundary; signing is requested
  /// later over the NIP-07 reverse service.
  Future<String> loginNip07(String pubkey) async {
    final response = await _account.loginNip07(
      LoginNip07Request(pubkey: pubkey.trim()),
    );
    await _refreshAccounts();
    return response.pubkey;
  }

  /// loginBunker registers a NIP-46 remote-signer account from a bunker:// URI.
  /// The signer holds the secret; the engine talks to it over its relays.
  Future<String> loginBunker(String uri) async {
    final response = await _account.loginBunker(
      LoginBunkerRequest(uri: uri.trim()),
    );
    await _refreshAccounts();
    return response.pubkey;
  }

  Future<void> selectAccount(String pubkey) async {
    await _account.selectAccount(SelectAccountRequest(pubkey: pubkey));
    activeAccount = pubkey;
  }

  Future<void> _refreshAccounts() async {
    final response = await _account.listAccounts(ListAccountsRequest());
    accounts = response.accounts.toList();
    activeAccount = response.activeAccount;
  }

  /// exportSecret returns the nsec for a local account. It is the only call
  /// that returns a secret, so the UI must gate it behind an explicit backup
  /// warning. External (NIP-07) accounts have no local secret and fail.
  Future<String> exportSecret(String pubkey) async {
    final response = await _account.exportSecret(
      ExportSecretRequest(pubkey: pubkey),
    );
    return response.nsec;
  }

  /// exportNpub renders a public key as an npub share string for "share your
  /// profile". The key is public, so external (NIP-07) accounts work too.
  Future<String> exportNpub(String pubkey) async {
    final response = await _account.encodeNpub(
      EncodeNpubRequest(pubkey: pubkey),
    );
    return response.npub;
  }

  /// deleteAccount removes a local key or external account and refreshes the
  /// account list.
  Future<void> deleteAccount(String pubkey) async {
    final response = await _account.deleteAccount(
      DeleteAccountRequest(pubkey: pubkey),
    );
    accounts = response.accounts.toList();
    activeAccount = response.activeAccount;
  }

  /// logoutAccount signs an account out of this device without forgetting its
  /// communities or deleting its local community data, so logging back in with
  /// the same key restores them. It refreshes the account list.
  Future<void> logoutAccount(String pubkey) async {
    final response = await _account.logoutAccount(
      LogoutAccountRequest(pubkey: pubkey),
    );
    accounts = response.accounts.toList();
    activeAccount = response.activeAccount;
  }

  /// listCommunities returns the account's rail. [CommunityRail.pending] marks
  /// an empty rail the engine has not confirmed yet (the Community List fetch
  /// is still running), so the caller can keep loading instead of rendering the
  /// no-communities empty state.
  Future<CommunityRail> listCommunities() async {
    final response = await _community
        .list(ListCommunitiesRequest())
        .timeout(_readTimeout);
    return CommunityRail(
      communities: response.communities
          .map((message) => Community.fromProto(message))
          .toList(),
      pending: response.pending,
    );
  }

  Future<Community> createCommunity({
    required String name,
    List<String> relays = const <String>[],
    bool publishGenesis = true,
  }) async {
    final response = await _community.create(
      CreateCommunityRequest(
        name: name,
        relays: relays,
        publishGenesis: publishGenesis,
      ),
    );
    return Community.fromProto(response.community);
  }

  Future<Community> joinLink(String link) async {
    final response = await _community.joinLink(
      JoinLinkRequest(link: link.trim()),
    );
    return Community.fromProto(response.community);
  }

  /// leaveCommunity departs a community: the engine publishes the Guestbook
  /// Leave and a Community List tombstone, then drops the local session.
  Future<void> leaveCommunity(String community) async {
    await _community.leave(LeaveCommunityRequest(community: community));
  }

  /// moveCommunity reorders the community rail by minting a fractional index
  /// in the account's self-encrypted Community List (CORD-02 §8). Empty
  /// [before]/[after] mean the start/end of the rail.
  Future<void> moveCommunity({
    required String community,
    String before = '',
    String after = '',
  }) async {
    await _community.move(
      MoveCommunityRequest(community: community, before: before, after: after),
    );
  }

  Future<List<Channel>> listChannels(String community) async {
    final response = await _channel
        .list(ListChannelsRequest(community: community))
        .timeout(_readTimeout);
    categoriesByCommunity[community] =
        response.categories.map(Category.fromProto).toList();
    return response.channels.map(Channel.fromProto).toList();
  }

  Future<Channel> createChannel({
    required String community,
    required String name,
    bool private = false,
    String view = '',
    String category = '',
  }) async {
    final response = await _channel.create(
      CreateChannelRequest(
        community: community,
        name: name,
        private: private,
        view: view,
        category: category,
      ),
    );
    return Channel.fromProto(response.channel);
  }

  Future<Channel> updateChannel({
    required String community,
    required String channel,
    required String name,
    required bool private,
    String view = '',
    String? category,
  }) async {
    final response = await _channel.update(
      UpdateChannelRequest(
        community: community,
        channel: channel,
        name: name,
        private: private,
        view: view,
        category: category ?? '',
        categorySet: category != null,
      ),
    );
    return Channel.fromProto(response.channel);
  }

  /// CORD-03 §1 channel security -------------------------------------------
  Future<void> makeChannelPrivate(String community, String channel) async {
    await _channel.makePrivate(
      ChannelSecurityRequest(community: community, channel: channel),
    );
  }

  /// makeChannelPublic reverts a private channel to the community-root plane,
  /// keeping its name, forum view, topic and category (CORD-03 §2).
  Future<void> makeChannelPublic(
    String community,
    String channel,
    String name,
  ) async {
    await updateChannel(
      community: community,
      channel: channel,
      name: name,
      private: false,
    );
  }

  Future<void> restrictChannelWriters(String community, String channel) async {
    await _channel.restrictWriters(
      ChannelSecurityRequest(community: community, channel: channel),
    );
  }

  Future<void> openChannelWriters(String community, String channel) async {
    await _channel.openWriters(
      ChannelSecurityRequest(community: community, channel: channel),
    );
  }

  Future<int> backfillChannelAccess(String community, String channel) async {
    final response = await _channel.backfillAccess(
      ChannelSecurityRequest(community: community, channel: channel),
    );
    return response.delivered;
  }

  Future<void> stopWriter({
    required String community,
    required String channel,
    required String member,
    required int from,
  }) async {
    await _channel.stopWriter(
      StopWriterRequest(
        community: community,
        channel: channel,
        member: member,
        from: Int64(from),
      ),
    );
  }

  Future<List<HeldPost>> heldPosts(String community, String channel) async {
    final response = await _channel.heldPosts(
      HeldPostsRequest(community: community, channel: channel),
    );
    return response.posts.map(HeldPost.fromProto).toList();
  }

  Future<List<WriterEntry>> channelWriters(String community, String channel) async {
    final response = await _channel.writers(
      WritersRequest(community: community, channel: channel),
    );
    return response.writers.map(WriterEntry.fromProto).toList();
  }

  Future<void> deleteChannel({
    required String community,
    required String channel,
  }) async {
    await _channel.delete(
      DeleteChannelRequest(community: community, channel: channel),
    );
  }

  /// moveChannel reorders a channel between two neighbours by minting a
  /// fractional index engine-side. Empty [before]/[after] mean the start/end
  /// of the list. The new order arrives on the next channel list reload.
  Future<void> moveChannel({
    required String community,
    required String channel,
    String before = '',
    String after = '',
  }) async {
    await _channel.move(
      MoveChannelRequest(
        community: community,
        channel: channel,
        before: before,
        after: after,
      ),
    );
  }

  /// CORD-03 §4 Category management ----------------------------------------
  /// upsertCategory creates a Category when [id] is empty, otherwise renames
  /// the named one. The new list arrives on the next channel reload.
  Future<Category> upsertCategory({
    required String community,
    String id = '',
    required String name,
  }) async {
    final response = await _channel.upsertCategory(
      UpsertCategoryRequest(community: community, category: id, name: name),
    );
    return Category.fromProto(response.category);
  }

  Future<void> deleteCategory({
    required String community,
    required String category,
  }) async {
    await _channel.deleteCategory(
      DeleteCategoryRequest(community: community, category: category),
    );
  }

  /// moveCategory places a group between two siblings (empty ids = ends).
  Future<void> moveCategory({
    required String community,
    required String category,
    String before = '',
    String after = '',
  }) async {
    await _channel.moveCategory(
      MoveCategoryRequest(
        community: community,
        category: category,
        before: before,
        after: after,
      ),
    );
  }

  /// setChannelCategory groups a channel, or uncategorizes it with an empty id.
  Future<void> setChannelCategory({
    required String community,
    required String channel,
    String category = '',
  }) async {
    await _channel.setChannelCategory(
      SetChannelCategoryRequest(
        community: community,
        channel: channel,
        category: category,
      ),
    );
  }

  /// history returns one page of a channel's stored messages, oldest first.
  /// Pass the oldest message of a previous page as [before] to load older
  /// messages; [HistoryPage.more] reports whether any remain.
  Future<HistoryPage> history(
    String community,
    String channel, {
    int limit = 200,
    Message? before,
  }) async {
    final response = await _message
        .history(
          HistoryRequest(
            community: community,
            channel: channel,
            limit: limit,
            beforeAt: before == null ? Int64.ZERO : Int64(before.at),
            beforeId: before?.id ?? '',
          ),
        )
        .timeout(_readTimeout);
    return HistoryPage(
      messages: response.messages.map(Message.fromProto).toList(),
      more: response.more,
      keyRotatedAt: response.keyRotatedAt.toInt(),
    );
  }

  /// openChannel is the composite first paint (RPC_TODO R3): one round-trip
  /// returns the newest message page plus the channel's thread rows, reaction
  /// tallies, pins and roles. Incremental refreshes keep using the granular
  /// calls so only the changed part is re-fetched.
  Future<OpenChannelPage> openChannel(
    String community,
    String channel, {
    int limit = 50,
  }) async {
    final response = await _channel
        .open(
          OpenChannelRequest(
            community: community,
            channel: channel,
            limit: limit,
          ),
        )
        .timeout(_readTimeout);
    return OpenChannelPage(
      messages: response.messages.map(Message.fromProto).toList(),
      more: response.more,
      keyRotatedAt: response.keyRotatedAt.toInt(),
      threadReplies: response.threadReplies.map(ThreadReply.fromProto).toList(),
      reactions: <String, List<Reaction>>{
        for (final group in response.reactions)
          group.target: group.reactions.map(Reaction.fromProto).toList(),
      },
      pins: response.pins.map(PinnedMessage.fromProto).toList(),
      roles: response.roles.map(Role.fromProto).toList(),
    );
  }

  /// historyFrom opens a channel's timeline at a specific message (a mention
  /// jump): the anchor plus the newer messages after it, oldest first.
  Future<HistoryPage> historyFrom(
    String community,
    String channel, {
    required int at,
    required String id,
    int limit = 200,
  }) async {
    final response = await _message
        .historyFrom(
          HistoryFromRequest(
            community: community,
            channel: channel,
            at: Int64(at),
            id: id,
            limit: limit,
          ),
        )
        .timeout(_readTimeout);
    return HistoryPage(
      messages: response.messages.map(Message.fromProto).toList(),
      more: response.more,
      keyRotatedAt: response.keyRotatedAt.toInt(),
    );
  }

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
    final response = await _message.send(
      SendMessageRequest(
        community: community,
        channel: channel,
        text: text,
        quoteId: quoteId,
        quoteAuthor: quoteAuthor,
        subject: subject,
        media: media.map((m) => m.toProto()).toList(),
        roleMentions: roleMentions,
        emojis: <Emoji>[
          for (final emoji in emojis)
            Emoji(shortcode: emoji.shortcode, url: emoji.url),
        ],
      ),
    );
    return Message.fromProto(response.message);
  }

  /// sendTyping publishes a best-effort typing indicator on a channel. The
  /// composer calls it (throttled) while it has input; a failure is left to the
  /// caller to ignore, since the indicator is transient.
  Future<void> sendTyping({
    required String community,
    required String channel,
  }) async {
    await _message
        .sendTyping(SendTypingRequest(community: community, channel: channel))
        .timeout(_readTimeout);
  }

  /// allHistory returns the newest messages across every channel of a
  /// community, oldest first, for the sidebar's "All messages" view. Each
  /// message carries its channel so the row can be labelled.
  Future<List<Message>> allHistory(String community, {int limit = 50}) async {
    final response = await _message
        .allHistory(AllHistoryRequest(community: community, limit: limit))
        .timeout(_readTimeout);
    return response.messages.map(Message.fromProto).toList();
  }

  /// messageById resolves one stored message by its rumor id, for NIP-C7
  /// inline-quote lookups whose target is outside the loaded window. Returns
  /// null when the message is not stored within the engine's bounded scan.
  Future<Message?> messageById({
    required String community,
    required String channel,
    required String id,
  }) async {
    final response = await _message
        .messageById(
          MessageByIdRequest(community: community, channel: channel, id: id),
        )
        .timeout(_readTimeout);
    if (!response.found) return null;
    return Message.fromProto(response.message);
  }

  /// sendThreadReply publishes a kind-1111 threaded reply and returns its local
  /// view. [root]/[parent] are rumor ids; the authors build the NIP-22 P/p tags.
  /// [quoteId]/[quoteAuthor] add a NIP-C7 inline quote (both empty for a plain
  /// reply), and [media] attaches NIP-92 `imeta` blobs like a chat message.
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
    final response = await _message.sendThreadReply(
      SendThreadReplyRequest(
        community: community,
        channel: channel,
        root: root,
        parent: parent,
        rootAuthor: rootAuthor,
        parentAuthor: parentAuthor,
        text: text,
        quoteId: quoteId,
        quoteAuthor: quoteAuthor,
        media: media.map((m) => m.toProto()).toList(),
        emojis: <Emoji>[
          for (final emoji in emojis)
            Emoji(shortcode: emoji.shortcode, url: emoji.url),
        ],
      ),
    );
    return ThreadReply.fromProto(response.reply);
  }

  /// threadReplies returns a thread's stored replies, oldest first. Pass the
  /// oldest reply of a page as [before] to load older replies.
  Future<ThreadReplyPage> threadReplies({
    required String community,
    required String channel,
    required String root,
    int limit = 200,
    ThreadReply? before,
  }) async {
    final response = await _message
        .threadReplies(
          ThreadRepliesRequest(
            community: community,
            channel: channel,
            root: root,
            limit: limit,
            beforeAt: before == null ? Int64.ZERO : Int64(before.at),
            beforeId: before?.id ?? '',
          ),
        )
        .timeout(_readTimeout);
    return ThreadReplyPage(
      replies: response.replies.map(ThreadReply.fromProto).toList(),
      more: response.more,
    );
  }

  /// threadSummaries returns per-root reply aggregates keyed by root id, for the
  /// timeline's grouped rows. Empty [roots] returns every root in the channel.
  Future<Map<String, ThreadSummary>> threadSummaries({
    required String community,
    required String channel,
    List<String> roots = const <String>[],
  }) async {
    final response = await _message
        .threadSummaries(
          ThreadSummariesRequest(
            community: community,
            channel: channel,
            roots: roots,
          ),
        )
        .timeout(_readTimeout);
    return <String, ThreadSummary>{
      for (final summary in response.summaries)
        summary.root: ThreadSummary.fromProto(summary),
    };
  }

  /// reactionSummaries returns per-target NIP-25 reaction tallies for a
  /// channel's messages, keyed by target rumor id. Empty [targets] returns every
  /// target in the channel.
  Future<Map<String, List<Reaction>>> reactionSummaries({
    required String community,
    required String channel,
    List<String> targets = const <String>[],
  }) async {
    final response = await _message
        .reactionSummaries(
          ReactionSummariesRequest(
            community: community,
            channel: channel,
            targets: targets,
          ),
        )
        .timeout(_readTimeout);
    return <String, List<Reaction>>{
      for (final group in response.messages)
        group.target: group.reactions.map(Reaction.fromProto).toList(),
    };
  }

  /// sendReaction publishes a NIP-25 reaction to [target] (a rumor id) and
  /// returns the reaction's rumor id, used to retract it. [content] is `+`, `-`,
  /// a native emoji, or a `:shortcode:`; [emojiUrl] carries the NIP-30 image for
  /// a custom emoji.
  Future<String> sendReaction({
    required String community,
    required String channel,
    required String target,
    String targetAuthor = '',
    required String content,
    String emojiUrl = '',
  }) async {
    final response = await _message.sendReaction(
      SendReactionRequest(
        community: community,
        channel: channel,
        target: target,
        targetAuthor: targetAuthor,
        content: content,
        emojiUrl: emojiUrl,
      ),
    );
    return response.id;
  }

  /// retractReaction removes the account's reaction by its rumor id (a NIP-09
  /// delete).
  Future<void> retractReaction({
    required String community,
    required String channel,
    required String id,
  }) async {
    await _message.retractReaction(
      RetractReactionRequest(community: community, channel: channel, id: id),
    );
  }

  /// rawEvent returns the JSON of one stored decrypted rumor, for the
  /// "Copy Event JSON" action. It returns null when the message is not stored
  /// within the engine's bounded scan.
  Future<String?> rawEvent({
    required String community,
    required String channel,
    required String id,
  }) async {
    final response = await _message
        .rawEvent(
          RawEventRequest(community: community, channel: channel, id: id),
        )
        .timeout(_readTimeout);
    if (!response.found) return null;
    return response.json;
  }

  /// dmConversations returns the account's NIP-17 conversations, newest first.
  Future<List<DmConversation>> dmConversations({String account = ''}) async {
    final response = await _dm
        .listConversations(dmpb.ListDmConversationsRequest(account: account))
        .timeout(_readTimeout);
    return response.conversations.map(DmConversation.fromProto).toList();
  }

  /// dmMessages returns a page of the conversation with [peer], oldest first.
  Future<DmPage> dmMessages({
    required String peer,
    String account = '',
    int limit = 200,
    int before = 0,
  }) async {
    final response = await _dm
        .listMessages(
          dmpb.ListDmMessagesRequest(
            account: account,
            peer: peer,
            limit: limit,
            before: Int64(before),
          ),
        )
        .timeout(_readTimeout);
    return DmPage(
      messages: response.messages.map(DmMessage.fromProto).toList(),
      more: response.more,
    );
  }

  /// sendDm seals and publishes a direct message. [warning] is empty on a clean
  /// send; when set, the message was stored locally but not delivered.
  Future<({DmMessage message, String warning})> sendDm({
    required String peer,
    required String text,
    String account = '',
  }) async {
    final response = await _dm.send(
      dmpb.SendDmRequest(account: account, peer: peer, text: text),
    );
    return (
      message: DmMessage.fromProto(response.message),
      warning: response.warning,
    );
  }

  /// markDmRead advances the account's read marker for [peer].
  Future<void> markDmRead({
    required String peer,
    required int at,
    String account = '',
  }) async {
    await _dm.markRead(
      dmpb.MarkDmReadRequest(account: account, peer: peer, at: Int64(at)),
    );
  }

  /// setDmMuted mutes or unmutes a DM conversation.
  Future<void> setDmMuted({
    required String peer,
    required bool muted,
    String account = '',
  }) async {
    await _dm.setMuted(
      dmpb.SetDmMutedRequest(account: account, peer: peer, muted: muted),
    );
  }

  /// blockDm blocks or unblocks a DM peer.
  Future<void> blockDm({
    required String peer,
    required bool blocked,
    String account = '',
  }) async {
    await _dm.block(
      dmpb.BlockDmRequest(account: account, peer: peer, blocked: blocked),
    );
  }

  /// listInvites returns the account's aggregated received invites, newest
  /// first.
  Future<List<InboxInvite>> listInvites({String account = ''}) async {
    final response = await _inbox
        .listInvites(inboxpb.ListInvitesRequest(account: account))
        .timeout(_readTimeout);
    return response.invites.map(InboxInvite.fromProto).toList();
  }

  /// markInviteHandled records that the user opened or joined an invite, by its
  /// id (link or community id).
  Future<void> markInviteHandled({
    required String link,
    required bool handled,
    String account = '',
  }) async {
    await _inbox.markInviteHandled(
      inboxpb.MarkInviteHandledRequest(
        account: account,
        link: link,
        handled: handled,
      ),
    );
  }

  /// joinInboxInvite joins a received invite by id and returns the joined
  /// community's id. A link invite resolves over the network; a Direct Invite
  /// (CORD-05 §6) uses its locally held bundle.
  Future<String> joinInboxInvite({
    required String id,
    String account = '',
  }) async {
    final response = await _inbox
        .joinInvite(inboxpb.JoinInviteRequest(account: account, id: id))
        .timeout(_readTimeout);
    return response.community;
  }

  /// listMentions returns the account's recent mentions across communities
  /// (newest first) and its mentions read marker.
  Future<({List<InboxMention> mentions, int readAt})> listMentions({
    String account = '',
  }) async {
    final response = await _inbox
        .listMentions(inboxpb.ListMentionsRequest(account: account))
        .timeout(_readTimeout);
    return (
      mentions: response.mentions.map(InboxMention.fromProto).toList(),
      readAt: response.readAt.toInt(),
    );
  }

  /// markMentionsRead advances the account's mentions read marker.
  Future<void> markMentionsRead({required int at, String account = ''}) async {
    await _inbox.markMentionsRead(
      inboxpb.MarkMentionsReadRequest(account: account, at: Int64(at)),
    );
  }

  /// getSystemRead returns the newest bundled release version the user has seen
  /// (empty when none), so the Inbox system row can show as unread.
  Future<String> getSystemRead() async {
    final response = await _inbox
        .getSystemRead(inboxpb.GetSystemReadRequest())
        .timeout(_readTimeout);
    return response.version;
  }

  /// markSystemRead records the newest release version the user has seen.
  Future<void> markSystemRead(String version) async {
    await _inbox.markSystemRead(
      inboxpb.MarkSystemReadRequest(version: version),
    );
  }

  /// pins returns a channel's CORD-04 §7 pinned messages, oldest first.
  Future<List<PinnedMessage>> pins({
    required String community,
    required String channel,
  }) async {
    final response = await _pins
        .list(pinspb.ListPinsRequest(community: community, channel: channel))
        .timeout(_readTimeout);
    return response.messages.map(PinnedMessage.fromProto).toList();
  }

  /// pinMessage adds a stored message to the channel's Pin List.
  Future<void> pinMessage({
    required String community,
    required String channel,
    required String message,
  }) async {
    await _pins.pin(
      pinspb.PinMessageRequest(
        community: community,
        channel: channel,
        message: message,
      ),
    );
  }

  /// unpinMessage removes a message from the channel's Pin List.
  Future<void> unpinMessage({
    required String community,
    required String channel,
    required String message,
  }) async {
    await _pins.unpin(
      pinspb.UnpinMessageRequest(
        community: community,
        channel: channel,
        message: message,
      ),
    );
  }

  /// subscribe opens one server stream of engine events, optionally limited to
  /// one community. The caller owns the subscription. The buffer is generous so
  /// a first-sync burst (control editions, guestbook changes) is absorbed while
  /// the UI builds rather than being dropped (GUI-26). The server batches a
  /// drained burst into one frame (RPC_TODO R4); flattening it here keeps the
  /// per-event stream consumers already expect.
  Stream<Event> subscribe({String community = ''}) {
    return _event
        .subscribe(
          SubscribeRequest(community: community),
          backpressure: const BackpressurePolicy.bufferDrop(bufferSize: 1024),
        )
        .expand((batch) => batch.events);
  }

  /// listMembers returns the folded memberlist. With [pubkeys] set it returns
  /// exactly those members (role resolution for a known author set) without
  /// loading the whole list; otherwise it returns the first page. Use
  /// [listMemberPage] to page through a large community.
  Future<List<Member>> listMembers(
    String community, {
    List<String> pubkeys = const <String>[],
  }) async {
    final response = await _community
        .listMembers(ListMembersRequest(community: community, pubkeys: pubkeys))
        .timeout(_readTimeout);
    return response.members.map(Member.fromProto).toList();
  }

  /// listMemberPage returns one page of the memberlist filtered by [query]
  /// (pubkey hex / npub substring), matching the engine's paging, plus the
  /// total matching count. With [grouped] the engine returns members ordered by
  /// section (owner, server roles by position, roleless), each member's
  /// group_id, and the per-section counts, so a client can page role sections
  /// without loading the whole memberlist (GUI-64).
  Future<MemberPage> listMemberPage({
    required String community,
    String query = '',
    int offset = 0,
    int limit = 0,
    bool grouped = false,
  }) async {
    final response = await _community
        .listMembers(
          ListMembersRequest(
            community: community,
            query: query,
            offset: offset,
            limit: limit,
            grouped: grouped,
          ),
        )
        .timeout(_readTimeout);
    return MemberPage(
      members: response.members.map(Member.fromProto).toList(),
      total: response.total,
      groupCounts: <String, int>{
        for (final group in response.groups) group.id: group.count,
      },
    );
  }

  /// getMedia fetches (and when keyed, decrypts) a CORD-02 §6 blob in Go, so
  /// the Web worker does the network and AES work off the Dart UI thread.
  /// Returns null when the media is absent or unreadable.
  Future<Uint8List?> getMedia(MediaRef pointer) async {
    if (pointer.isEmpty) return null;
    final response = await _community
        .getMedia(
          GetMediaRequest(
            pointer: MediaPointer(
              url: pointer.url,
              key: pointer.key,
              nonce: pointer.nonce,
              hash: pointer.hash,
            ),
          ),
        )
        .timeout(_readTimeout);
    if (!response.found || response.data.isEmpty) return null;
    return Uint8List.fromList(response.data);
  }

  /// uploadMedia encrypts (optionally) and uploads bytes to a Blossom server in
  /// Go (BUD-02), returning the CORD-02 §6 pointer to attach or store. Pass
  /// [server] to override the configured default; empty uses the first
  /// configured Blossom server.
  Future<MediaRef> uploadMedia({
    required String contentType,
    required Uint8List data,
    String server = '',
    String account = '',
    bool encrypt = true,
  }) async {
    final response = await _community
        .uploadMedia(
          UploadMediaRequest(
            account: account,
            server: server,
            contentType: contentType,
            data: data,
            encrypt: encrypt,
          ),
        )
        .timeout(_uploadTimeout);
    return MediaRef.fromProto(response.pointer);
  }

  /// setCommunityMedia republishes the community metadata with a new icon
  /// and/or banner (or clears them).
  Future<void> setCommunityMedia({
    required String community,
    MediaRef? icon,
    bool clearIcon = false,
    MediaRef? banner,
    bool clearBanner = false,
  }) async {
    await _community.setCommunityMedia(
      SetCommunityMediaRequest(
        community: community,
        icon: icon?.toProto(),
        removeIcon: clearIcon,
        banner: banner?.toProto(),
        removeBanner: clearBanner,
      ),
    );
  }

  /// profiles resolves kind-0 metadata (names, avatars) for a set of authors.
  /// Pass community to query that community's relays, or leave it empty to use
  /// the configured relays. Authors without metadata are absent from the
  /// result, so callers fall back to a shortened key.
  ///
  /// The lookup is split into [_profileBatchSize] chunks so a large author set
  /// (a big member list) never becomes one huge relay filter: each chunk is a
  /// bounded kind-0 query, and the engine verifies only that chunk's events, so
  /// the single Web worker is not blocked by one giant batch (perf).
  Future<Map<String, Profile>> profiles({
    String community = '',
    required List<String> pubkeys,
  }) async {
    if (pubkeys.isEmpty) return const <String, Profile>{};
    final out = <String, Profile>{};
    for (var i = 0; i < pubkeys.length; i += _profileBatchSize) {
      final end = (i + _profileBatchSize).clamp(0, pubkeys.length);
      final response = await _profile.getProfiles(
        GetProfilesRequest(
          community: community,
          pubkeys: pubkeys.sublist(i, end),
        ),
      );
      for (final profile in response.profiles) {
        out[profile.pubkey] = Profile.fromProto(profile);
      }
    }
    return out;
  }

  /// publishProfile republishes the active account's kind-0 metadata (NIP-01)
  /// and returns the profile the engine cached, so the caller can repaint
  /// without another relay lookup. Empty fields clear their key; keys the engine
  /// does not model (banner, website, ...) are preserved. [account] defaults to
  /// the active account.
  Future<Profile> publishProfile({
    String account = '',
    required String name,
    required String displayName,
    required String about,
    required String picture,
    required String nip05,
    bool bot = false,
  }) async {
    final response = await _profile
        .publishProfile(
          PublishProfileRequest(
            account: account,
            name: name,
            displayName: displayName,
            about: about,
            picture: picture,
            nip05: nip05,
            bot: bot,
          ),
        )
        .timeout(_readTimeout);
    return Profile.fromProto(response.profile);
  }

  /// mentionLabel resolves the kind-0 display name of a NIP-27 mentioned
  /// pubkey (hex), for the `@name` label. It returns null when the author has
  /// no metadata (or only an empty name), so the caller falls back to the
  /// shortened npub. Pass community to query that community's relays, or leave
  /// it empty to use the configured relays.
  Future<String?> mentionLabel(String pubkey, {String community = ''}) async {
    if (pubkey.isEmpty) return null;
    final resolved = await profiles(community: community, pubkeys: [pubkey]);
    final label = resolved[pubkey]?.label ?? '';
    return label.isEmpty ? null : label;
  }

  /// resolveReference fetches a link-preview card for a Nostr reference found
  /// in a message (an invite link or a bare naddr). Returns null when there is
  /// nothing to show: no relay hints, an unknown coordinate, or an empty card.
  /// A valid invite link whose bundle could not be opened is returned with
  /// [ReferencePreview.error] set, so the URL-route dialog can explain it; chat
  /// still treats it as empty.
  ///
  /// [timeoutMs] raises the engine's fetch bound for a user-initiated lookup
  /// (the URL-route dialog); 0 keeps the 12s chat-preview default.
  Future<ReferencePreview?> resolveReference(
    String reference, {
    int timeoutMs = 0,
  }) async {
    if (reference.isEmpty) return null;
    final response = await _reference
        .resolve(
          ResolveReferenceRequest(reference: reference, timeoutMs: timeoutMs),
        )
        .timeout(
          timeoutMs > 0
              ? const Duration(seconds: 60)
              : _readTimeout,
        );
    final preview = ReferencePreview.fromProto(response);
    if (preview.error.isNotEmpty) return preview;
    return preview.isEmpty ? null : preview;
  }

  /// streamDiscoverCommunities streams Armada's Discover public-community
  /// directory (kind-3314 announcements), newest first. On the first page
  /// ([until] = 0) the engine's cached snapshot is emitted immediately, then
  /// revalidated with fresh listings. Each [DiscoverListing] carries one
  /// community; a [DiscoverPageEnd] ends every page with the cursor for the
  /// next, older page (0 = no more).
  Stream<DiscoverUpdate> streamDiscoverCommunities({
    int limit = 0,
    int until = 0,
  }) {
    return _discover
        .streamCommunities(
          StreamDiscoverCommunitiesRequest(limit: limit, until: Int64(until)),
          backpressure: const BackpressurePolicy.bufferDrop(bufferSize: 512),
        )
        .map(_discoverUpdate);
  }

  /// permissions returns the active account's effective permissions in a
  /// community. Used to gate staff affordances; the engine re-checks writes.
  Future<CommunityPermissions> permissions(String community) async {
    final response = await _admin
        .permissions(PermissionsRequest(community: community))
        .timeout(_readTimeout);
    return CommunityPermissions.fromProto(response);
  }

  /// canAct returns the subset of [bits] the active account may apply to
  /// [target] (CORD-04 §3): the bit must be held and the account must strictly
  /// outrank the target. Used to hide moderation actions the engine would
  /// reject; the writes still re-check.
  Future<int> canAct({
    required String community,
    required String target,
    required int bits,
  }) async {
    final response = await _admin
        .canAct(
          CanActRequest(
            community: community,
            target: target,
            bits: Int64(bits),
          ),
        )
        .timeout(_readTimeout);
    return response.allowed.toInt();
  }

  Future<List<Role>> roles(String community) async {
    final response = await _admin
        .roles(RolesRequest(community: community))
        .timeout(_readTimeout);
    return response.roles.map(Role.fromProto).toList();
  }

  /// activateRolesV2 performs the owner-signed one-way migration to Roles v2.
  Future<void> activateRolesV2(String community) async {
    await _admin.activateRolesV2(ActivateRolesV2Request(community: community));
  }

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
    final response = await _admin.upsertRole(
      UpsertRoleRequest(
        community: community,
        id: id,
        name: name,
        permissions: Int64(permissions),
        position: position,
        color: color,
        scopeChannel: scopeChannel,
        rank: rank,
        display: display,
        mentionable: mentionable,
      ),
    );
    return Role.fromProto(response.role);
  }

  /// channelOverwrites lists a channel's vsk 14 overwrites and the scope they
  /// live at: the channel itself or the Category it syncs to.
  Future<({String scope, List<ChannelOverwrite> overwrites})>
  channelOverwrites({
    required String community,
    required String channel,
  }) async {
    final response = await _admin
        .channelOverwrites(
          ChannelOverwritesRequest(community: community, channel: channel),
        )
        .timeout(_readTimeout);
    return (
      scope: response.scope,
      overwrites: response.overwrites.map(ChannelOverwrite.fromProto).toList(),
    );
  }

  /// setChannelOverwrite publishes one allow/deny override for @everyone, a
  /// role, or a member. Zero allow and deny clear the explicit override. Pass
  /// [scope] to write a Category scope directly (role access editor).
  Future<void> setChannelOverwrite({
    required String community,
    required String channel,
    String scope = '',
    required String kind,
    String target = '',
    int allow = 0,
    int deny = 0,
  }) async {
    await _admin.setChannelOverwrite(
      SetChannelOverwriteRequest(
        community: community,
        channel: channel,
        scope: scope,
        kind: kind,
        target: target,
        allow: Int64(allow),
        deny: Int64(deny),
      ),
    );
  }

  /// allOverwrites lists every active vsk 14 overwrite grouped by scope. The
  /// role access editor filters the group for one role.
  Future<List<OverwriteScope>> allOverwrites(String community) async {
    final response = await _admin
        .allOverwrites(AllOverwritesRequest(community: community))
        .timeout(_readTimeout);
    return response.scopes.map(OverwriteScope.fromProto).toList();
  }

  /// setChannelSync links a channel to its Category's overwrites (vsk 17), or
  /// clears the link when [category] is empty.
  Future<void> setChannelSync({
    required String community,
    required String channel,
    String category = '',
  }) async {
    await _admin.setChannelSync(
      SetChannelSyncRequest(
        community: community,
        channel: channel,
        category: category,
      ),
    );
  }

  Future<void> grant({
    required String community,
    required String member,
    required List<String> roles,
  }) async {
    await _admin.grant(
      GrantRequest(community: community, member: member, roles: roles),
    );
  }

  Future<List<String>> banlist(String community) async {
    final response = await _admin
        .banlist(BanlistRequest(community: community))
        .timeout(_readTimeout);
    return response.members.toList();
  }

  Future<void> setBanlist({
    required String community,
    required List<String> members,
  }) async {
    await _admin.setBanlist(
      SetBanlistRequest(community: community, members: members),
    );
  }

  Future<void> kick({required String community, required String member}) async {
    await _admin.kick(KickRequest(community: community, member: member));
  }

  /// setTimeout publishes a Guestbook Timeout (CORD-04 §8). until=0 lifts it.
  Future<void> setTimeout({
    required String community,
    required String member,
    required int until,
  }) async {
    await _admin.setTimeout(
      SetTimeoutRequest(
        community: community,
        member: member,
        until: Int64(until),
      ),
    );
  }

  /// setNickname publishes a Guestbook Nickname (CORD-04 §10). Empty clears it.
  Future<void> setNickname({
    required String community,
    required String member,
    required String name,
  }) async {
    await _admin.setNickname(
      SetNicknameRequest(community: community, member: member, name: name),
    );
  }

  Future<void> setMetadata({
    required String community,
    required String name,
    required String description,
    required List<String> relays,
    required int messageExpiration,
  }) async {
    await _admin.setMetadata(
      SetMetadataRequest(
        community: community,
        name: name,
        description: description,
        relays: relays,
        messageExpiration: Int64(messageExpiration),
      ),
    );
  }

  Future<int> refound({
    required String community,
    required List<String> remove,
  }) async {
    final response = await _admin.refound(
      RefoundRequest(community: community, remove: remove),
    );
    return response.epoch.toInt();
  }

  Future<void> dissolve(String community) async {
    await _admin.dissolve(DissolveRequest(community: community));
  }

  Future<AppSettings> getSettings() async {
    final response = await _app.getSettings(apppb.GetSettingsRequest());
    settings = AppSettings.fromProto(response.settings);
    return settings;
  }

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
    final response = await _app.setSettings(
      apppb.SetSettingsRequest(
        settings: apppb.Settings(
          relays: relays,
          inboxRelays: inboxRelays,
          dmRelays: dmRelays,
          theme: theme,
          locale: locale,
          broker: broker,
          blossomServers: blossomServers,
          inviteLinkBase: inviteLinkBase,
        ),
      ),
    );
    settings = AppSettings.fromProto(response.settings);
    return settings;
  }

  /// inviteLinkBase is where shareable invite links point: the configured
  /// base URL, or on Web the app's own serving origin (honouring a Subpath
  /// deployment). Native has no serving origin, so an unset base returns an
  /// empty string and invites keep the bare `naddr#fragment` form.
  String get inviteLinkBase {
    final configured = settings.inviteLinkBase.trim();
    if (configured.isNotEmpty) {
      return configured.replaceFirst(RegExp(r'/+$'), '');
    }
    return appBaseUrl();
  }

  Future<Invite> createInvite({
    required String community,
    String label = '',
  }) async {
    final response = await _invite.create(
      CreateInviteRequest(community: community, label: label),
    );
    return Invite.fromProto(response).withBase(inviteLinkBase);
  }

  Future<void> revokeInvite({
    required String community,
    required String signer,
  }) async {
    await _invite.revoke(
      RevokeInviteRequest(community: community, signer: signer),
    );
  }

  /// sendDirectInvite giftwraps the invite bundle straight to a known recipient
  /// (CORD-05 §6) instead of minting a shareable link. [recipient] is an
  /// npub1.../nprofile1... code or a 64-hex pubkey.
  Future<void> sendDirectInvite({
    required String community,
    required String recipient,
    String label = '',
    int expiresAt = 0,
  }) async {
    await _invite.sendDirect(
      SendDirectInviteRequest(
        community: community,
        recipient: recipient.trim(),
        label: label,
        expiresAt: Int64(expiresAt),
      ),
    );
  }

  /// syncCommunity runs a differential sync pass for one community and folds
  /// whatever it stored. It is state-only by default (Control/Guestbook/
  /// dissolution); pass [full] for the explicit "sync everything" pass that
  /// also pulls every channel, which is how dropped live events are recovered.
  /// The engine also emits a SyncEvent on the stream.
  Future<SyncResult> syncCommunity(
    String community, {
    bool full = false,
  }) async {
    final response = await _sync.sync(
      SyncRequest(community: community, full: full),
    );
    return SyncResult.fromProto(response);
  }

  /// runSession starts a community's live subscription loop if it is stopped.
  Future<void> runSession(String community) async {
    await _sync.run(RunRequest(community: community));
  }

  /// stopSession cancels a community's live subscription loop.
  Future<void> stopSession(String community) async {
    await _sync.stop(StopRequest(community: community));
  }

  /// reconnect is the manual recovery path behind the offline banner (GUI-12).
  /// It first asks the engine to forget relay connect-failure cooldowns and
  /// redial every relay (a cooling relay is otherwise skipped until its
  /// cooldown ends, which made the button a no-op), then restarts every local
  /// community's live subscription. It reads the community list from the status
  /// snapshot (no network I/O) and a failure for one community does not stop
  /// the rest.
  Future<void> reconnect() async {
    final communities = (await status()).running.keys;
    try {
      await _sync.reconnect(ReconnectRequest());
    } catch (_) {
      // An engine without the RPC still gets the subscription restart below.
    }
    for (final community in communities) {
      try {
        await stopSession(community);
        await runSession(community);
      } catch (_) {
        // Best effort: a single community must not block the others.
      }
    }
  }

  /// status reports dropped-event counts and each community's Run state.
  Future<SyncStatus> status() async {
    final response = await _sync.status(StatusRequest());
    return SyncStatus.fromProto(response);
  }

  /// voiceRoom returns the SFU room name for a channel's call (CORD-07 §1).
  Future<String> voiceRoom({
    required String community,
    required String channel,
  }) async {
    final response = await _voice.roomName(
      RoomNameRequest(community: community, channel: channel),
    );
    return response.room;
  }

  /// senderKey derives the per-identity E2EE frame key for a publisher. The
  /// media root never leaves the engine.
  Future<Uint8List> senderKey({
    required String community,
    required String channel,
    required String identity,
  }) async {
    final response = await _voice.senderKey(
      SenderKeyRequest(
        community: community,
        channel: channel,
        identity: identity,
      ),
    );
    return Uint8List.fromList(response.key);
  }

  /// presence streams call presence for one channel. The caller owns the
  /// subscription.
  Stream<Presence> presence({
    required String community,
    required String channel,
  }) {
    return _voice
        .presence(
          PresenceRequest(community: community, channel: channel),
          backpressure: const BackpressurePolicy.bufferDrop(bufferSize: 64),
        )
        .map(Presence.fromProto);
  }

  /// rendezvous resolves the broker to converge on for a channel's call.
  Future<Rendezvous> rendezvous({
    required String community,
    required String channel,
    String origin = '',
  }) async {
    final response = await _voice.rendezvous(
      RendezvousRequest(community: community, channel: channel, origin: origin),
    );
    return Rendezvous.fromProto(response);
  }

  /// brokerGrant returns the token URL and a signed Authorization header.
  Future<BrokerGrant> brokerGrant({
    required String community,
    required String channel,
    required String broker,
  }) async {
    final response = await _voice.brokerGrant(
      BrokerGrantRequest(
        community: community,
        channel: channel,
        broker: broker,
      ),
    );
    return BrokerGrant.fromProto(response);
  }

  /// fetchBrokerToken performs the actual token fetch for a [grant]. The URL
  /// and Authorization header come from the engine; the secret never leaves it.
  Future<BrokerToken> fetchBrokerToken(BrokerGrant grant) async {
    final response = await http.get(
      Uri.parse(grant.url),
      headers: <String, String>{'Authorization': grant.authorization},
    );
    if (response.statusCode != 200) {
      throw StateError('broker returned ${response.statusCode}');
    }
    final decoded = jsonDecode(response.body) as Map<String, dynamic>;
    return BrokerToken(
      identity: (decoded['identity'] as String?) ?? '',
      token: (decoded['token'] as String?) ?? '',
      url: (decoded['url'] as String?) ?? '',
    );
  }

  /// joinCall starts the presence heartbeat for a channel. Media is not
  /// connected here (see GUI-6); the caller joins the SFU separately.
  Future<void> joinCall({
    required String community,
    required String channel,
    required String broker,
    required String identity,
  }) async {
    await _voice.joinCall(
      JoinCallRequest(
        community: community,
        channel: channel,
        broker: broker,
        identity: identity,
      ),
    );
  }

  /// leaveCall cancels the presence heartbeat for a channel.
  Future<void> leaveCall({
    required String community,
    required String channel,
  }) async {
    await _voice.leaveCall(
      LeaveCallRequest(community: community, channel: channel),
    );
  }

  /// sendDirective publishes a CORD-07 §7 moderation action in a call.
  /// [verb] is one of mute/unmute/deafen/undeafen/move/disconnect.
  Future<void> sendDirective({
    required String community,
    required String channel,
    required String target,
    required String verb,
    String to = '',
  }) async {
    await _voice.directive(
      DirectiveRequest(
        community: community,
        channel: channel,
        target: target,
        verb: verb,
        to: to,
      ),
    );
  }

  /// directiveState reports the standing orders on a call participant.
  Future<DirectiveState> directiveState({
    required String community,
    required String channel,
    required String target,
  }) async {
    final response = await _voice.directiveState(
      DirectiveStateRequest(
        community: community,
        channel: channel,
        target: target,
      ),
    );
    return DirectiveState.fromProto(response);
  }

  /// canModerate is a UI affordance for the CORD-04 bit a directive needs.
  Future<bool> canModerate({
    required String community,
    required String target,
    required int bit,
  }) async {
    final response = await _voice.canModerate(
      CanModerateRequest(
        community: community,
        target: target,
        bit: Int64(bit),
      ),
    );
    return response.allowed;
  }

  /// callParticipants returns the fresh, verified call participants.
  Future<List<CallParticipant>> callParticipants({
    required String community,
    required String channel,
  }) async {
    final response = await _voice.participants(
      ParticipantsRequest(community: community, channel: channel),
    );
    return response.participants.map(CallParticipant.fromProto).toList();
  }
}
