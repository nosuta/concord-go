import 'package:concord/api/concord_api.dart';
import 'package:concord/data/community_repository.dart';
import 'package:concord/data/discover_repository.dart';
import 'package:concord/data/inbox_repository.dart';
import 'package:concord/data/members_repository.dart';
import 'package:concord/data/read_repository.dart';
import 'package:concord/data/scroll_memory.dart';
import 'package:concord/data/timeline_repository.dart';

/// ConcordData is the app's per-account repository layer: the single owner of
/// the read models the UI renders. Views subscribe to a repository instead of
/// fetching, caching, and refreshing on their own.
///
/// It is scoped to one [ConcordApi] AND one active account. Use [of] to get the
/// repositories for the api a widget was given; if the active account changed
/// since the container was created, [of] swaps in a fresh, empty container so no
/// snapshot from the previous account leaks across. [clear] drops everything on
/// logout or an engine rebuild.
class ConcordData {
  ConcordData._(this.api, this.account) {
    communities = CommunityRepository(api: api);
    channels = ReadRepository<String, List<Channel>>(
      load: api.listChannels,
      freshFor: const Duration(seconds: 10),
      // An empty list is a transient pre-sync state: serve it so the view can
      // render, but never mark it fresh, so ensure() keeps retrying.
      isEmpty: (list) => list.isEmpty,
      maxEntries: 64,
    );
    timelines = TimelineRepository(api: api);
    members = MembersRepository(api: api);
    inbox = InboxRepository(api: api);
    discover = DiscoverRepository(api: api);
  }

  static final Map<ConcordApi, ConcordData> _instances =
      <ConcordApi, ConcordData>{};

  /// of returns the repositories bound to [api] for its current active account.
  /// Switching accounts (a NIP-07 login) returns a fresh container, so the rail
  /// and Inbox cannot show the previous account's data even if a caller forgot
  /// to [clear] first.
  static ConcordData of(ConcordApi api) {
    final existing = _instances[api];
    if (existing != null && existing.account == api.activeAccount) {
      return existing;
    }
    existing?.dispose();
    final fresh = ConcordData._(api, api.activeAccount);
    _instances[api] = fresh;
    return fresh;
  }

  /// clear disposes every repository for every api. Call it wherever the L1
  /// caches are cleared (logout, account switch, engine rebuild).
  static void clear() {
    for (final data in _instances.values) {
      data.dispose();
    }
    _instances.clear();
    ScrollMemory.clear();
  }

  final ConcordApi api;

  /// account is the active account this container was built for.
  final String account;

  /// communities is the account's community rail.
  late final CommunityRepository communities;

  /// channels is the community's channel list, keyed by community id.
  late final ReadRepository<String, List<Channel>> channels;

  /// timelines is the per-channel timeline read model.
  late final TimelineRepository timelines;

  /// members is the per-community member panel read model.
  late final MembersRepository members;

  /// inbox is the account-level Inbox read model (DM, invites, mentions).
  late final InboxRepository inbox;

  /// discover is the public-community directory read model.
  late final DiscoverRepository discover;

  void dispose() {
    communities.dispose();
    channels.dispose();
    timelines.dispose();
    members.dispose();
    inbox.dispose();
    discover.dispose();
  }
}
