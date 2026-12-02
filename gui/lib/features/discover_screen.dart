import 'dart:typed_data';

import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/data/discover_repository.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/hex_pattern_placeholder.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';

/// DiscoverSection is one row of the Discover workspace's left list. Only
/// Communities ships today; the enum is the extension point for future sections
/// (Users, Plugins, ...): add a value and a [label]/[icon] arm, and the section
/// list and the content switch pick it up.
enum DiscoverSection {
  communities;

  String label(AppLocalizations l) => switch (this) {
    DiscoverSection.communities => l.discoverCommunities,
  };

  IconData get icon => switch (this) {
    DiscoverSection.communities => Icons.groups_outlined,
  };
}

/// DiscoverSectionList is the Discover workspace's middle column: the section
/// picker, mirroring the channel sidebar's role in a community workspace.
class DiscoverSectionList extends StatelessWidget {
  const DiscoverSectionList({
    super.key,
    required this.selected,
    required this.onSelect,
  });

  final DiscoverSection selected;
  final ValueChanged<DiscoverSection> onSelect;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        SizedBox(
          height: 52,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Row(
              children: [
                const Icon(Icons.explore_outlined, size: 18),
                const SizedBox(width: 8),
                Text(l.discover, style: theme.textTheme.titleMedium),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        for (final section in DiscoverSection.values)
          ListTile(
            key: Key('discover-section-${section.name}'),
            selected: section == selected,
            leading: Icon(section.icon),
            title: Text(section.label(l)),
            onTap: () => onSelect(section),
          ),
      ],
    );
  }
}

/// DiscoverScreen is the Discover workspace's content pane. It renders the
/// selected section from the shared [DiscoverRepository], so navigating away and
/// back paints from memory (the engine also serves a persisted snapshot on a
/// cold start). Communities supports client-side search and infinite scroll.
class DiscoverScreen extends StatefulWidget {
  const DiscoverScreen({
    super.key,
    required this.api,
    required this.section,
    required this.onJoin,
    required this.onOpen,
    this.onBack,
  });

  final ConcordApi api;
  final DiscoverSection section;

  /// onJoin is invoked with the card's listing; the parent runs the actual join
  /// and switches to the joined community.
  final Future<void> Function(DiscoveredCommunity) onJoin;

  /// onOpen switches to an already-joined community by id.
  final ValueChanged<String> onOpen;

  /// onBack is the portrait layout's affordance back to the section list.
  final VoidCallback? onBack;

  @override
  State<DiscoverScreen> createState() => _DiscoverScreenState();
}

class _DiscoverScreenState extends State<DiscoverScreen> {
  final TextEditingController _search = TextEditingController();
  final ScrollController _scroll = ScrollController();
  late final DiscoverRepository _repo;

  /// _joining is the link whose join is in flight, for the button's spinner.
  String? _joining;

  @override
  void initState() {
    super.initState();
    _repo = ConcordData.of(widget.api).discover;
    _search.text = _repo.query;
    _scroll.addListener(_onScroll);
    _repo.ensure();
  }

  @override
  void dispose() {
    _scroll.removeListener(_onScroll);
    _scroll.dispose();
    _search.dispose();
    super.dispose();
  }

  /// _onScroll loads the next page as the view approaches the end.
  void _onScroll() {
    if (!_scroll.hasClients) return;
    final position = _scroll.position;
    if (position.pixels >= position.maxScrollExtent - 400) {
      _repo.loadMore();
    }
  }

  Future<void> _join(DiscoveredCommunity community) async {
    final l = AppLocalizations.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l.joinInviteTitle),
        content: Text(l.joinInviteBody(community.displayName)),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(l.cancel),
          ),
          FilledButton(
            key: const Key('discover-join-confirm'),
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(l.join),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    setState(() => _joining = community.link);
    try {
      await widget.onJoin(community);
    } finally {
      if (mounted) setState(() => _joining = null);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    // stretch so the scroll area spans the whole pane: with the default center
    // alignment the body sizes to the card grid, leaving the side margins
    // unscrollable.
    return ListenableBuilder(
      listenable: _repo,
      builder: (context, _) => Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          _header(context, l),
          Expanded(child: _body(context, l)),
        ],
      ),
    );
  }

  Widget _header(BuildContext context, AppLocalizations l) {
    final theme = Theme.of(context);
    return SizedBox(
      height: 52,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 8),
        child: Row(
          children: [
            if (widget.onBack != null)
              BackButton(onPressed: widget.onBack)
            else
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 4),
                child: Icon(widget.section.icon, size: 18),
              ),
            const SizedBox(width: 4),
            Expanded(
              child: TextField(
                key: const Key('discover-search'),
                controller: _search,
                textInputAction: TextInputAction.search,
                onChanged: _repo.setQuery,
                decoration: InputDecoration(
                  isDense: true,
                  border: InputBorder.none,
                  hintText: l.discoverSearchHint,
                  hintStyle: theme.textTheme.bodyMedium?.copyWith(
                    color: theme.colorScheme.onSurfaceVariant,
                  ),
                  prefixIcon: const Icon(Icons.search, size: 18),
                  suffixIcon: _repo.query.isEmpty
                      ? null
                      : IconButton(
                          key: const Key('discover-search-clear'),
                          icon: const Icon(Icons.close, size: 18),
                          onPressed: () {
                            _search.clear();
                            _repo.setQuery('');
                          },
                        ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _body(BuildContext context, AppLocalizations l) {
    final repo = _repo;
    if (repo.loading && repo.communities.isEmpty) {
      return LoadingStatus(label: l.loadingDirectory);
    }
    if (repo.failed && repo.communities.isEmpty) {
      return _state(
        context,
        icon: Icons.cloud_off_outlined,
        message: l.discoverLoadFailed,
        action: FilledButton.icon(
          onPressed: repo.retry,
          icon: const Icon(Icons.refresh, size: 18),
          label: Text(l.retry),
        ),
      );
    }
    if (repo.communities.isEmpty) {
      return _state(
        context,
        icon: Icons.travel_explore_outlined,
        message: l.discoverEmpty,
      );
    }
    final items = repo.visible;
    if (items.isEmpty) {
      return _state(
        context,
        icon: Icons.search_off_outlined,
        message: l.discoverNoMatches,
        action: repo.loadingMore
            ? LoadingStatus(compact: true, label: l.loadingDirectory)
            : null,
      );
    }
    return LayoutBuilder(
      builder: (context, constraints) {
        const spacing = 16.0;
        const target = 300.0;
        const maxContent = 1080.0;
        final width = constraints.maxWidth;
        // The ListView pads the pane by [spacing] on each side, so rows lay out
        // inside width - 2*spacing. Cap and center the grid so cards do not
        // stretch edge-to-edge on a wide window; the scroll view still spans the
        // whole pane, so dragging anywhere (including the side margins) scrolls.
        final available = width - spacing * 2;
        final contentWidth = available > maxContent ? maxContent : available;
        final columns = contentWidth < target + spacing * 2
            ? 1
            : ((contentWidth - spacing) / (target + spacing)).floor().clamp(
                1,
                4,
              );
        final cardWidth = (contentWidth - spacing * (columns - 1)) / columns;
        // Lazy rows: a ListView builds only the visible rows, so only their
        // cards fetch avatars / community media. A non-lazy Wrap built and
        // fetched every listing at once, which starved the Web main thread on a
        // large directory.
        final rows = (items.length + columns - 1) ~/ columns;
        return ListView.builder(
          controller: _scroll,
          padding: const EdgeInsets.all(spacing),
          itemCount: rows + (repo.loadingMore ? 1 : 0),
          itemBuilder: (context, index) {
            if (index >= rows) {
              return const Padding(
                padding: EdgeInsets.symmetric(vertical: 16),
                child: Center(child: CircularProgressIndicator()),
              );
            }
            final start = index * columns;
            final end = start + columns > items.length
                ? items.length
                : start + columns;
            return Padding(
              padding: const EdgeInsets.only(bottom: spacing),
              child: Center(
                child: SizedBox(
                  width: contentWidth,
                  child: Row(
                    mainAxisAlignment: MainAxisAlignment.center,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      for (var i = start; i < end; i++) ...[
                        if (i > start) const SizedBox(width: spacing),
                        SizedBox(
                          width: cardWidth,
                          child: DiscoverCommunityCard(
                            key: ValueKey('discover-${items[i].linkSigner}'),
                            community: items[i],
                            inviterProfile: repo.profiles[items[i].inviter],
                            joined:
                                items[i].community.isNotEmpty &&
                                repo.joined.contains(items[i].community),
                            joining: _joining == items[i].link,
                            onJoin: () => _join(items[i]),
                            onOpen: () => widget.onOpen(items[i].community),
                          ),
                        ),
                      ],
                    ],
                  ),
                ),
              ),
            );
          },
        );
      },
    );
  }

  Widget _state(
    BuildContext context, {
    required IconData icon,
    required String message,
    Widget? action,
  }) {
    final theme = Theme.of(context);
    return Center(
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 360),
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(icon, size: 40, color: theme.colorScheme.onSurfaceVariant),
              const SizedBox(height: 12),
              Text(
                message,
                textAlign: TextAlign.center,
                style: theme.textTheme.bodyMedium?.copyWith(
                  color: theme.colorScheme.onSurfaceVariant,
                ),
              ),
              if (action != null) ...[const SizedBox(height: 16), action],
            ],
          ),
        ),
      ),
    );
  }
}

/// DiscoverCommunityCard renders one public listing: banner (omitted entirely
/// when the bundle carries none), icon, name, description, the community's
/// relays, the inviter (avatar + name) and a Join button — or Open when the
/// account already belongs to the community.
class DiscoverCommunityCard extends StatelessWidget {
  const DiscoverCommunityCard({
    super.key,
    required this.community,
    required this.inviterProfile,
    required this.joined,
    required this.joining,
    required this.onJoin,
    required this.onOpen,
  });

  final DiscoveredCommunity community;
  final Profile? inviterProfile;
  final bool joined;
  final bool joining;
  final VoidCallback onJoin;
  final VoidCallback onOpen;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final name = community.displayName;
    final inviter = authorLabel(community.inviter, inviterProfile);
    final description = community.description.trim();
    return Card(
      margin: EdgeInsets.zero,
      clipBehavior: Clip.antiAlias,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          // No banner area at all when the bundle carries none (the card is
          // simply shorter; the wrap layout handles variable heights).
          if (community.banner != null) _banner(),
          Padding(
            padding: const EdgeInsets.all(12),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    _icon(),
                    const SizedBox(width: 10),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            name,
                            style: theme.textTheme.titleMedium,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                          ),
                          if (community.channelCount > 0)
                            Text(
                              l.referenceChannelCount(community.channelCount),
                              style: theme.textTheme.bodySmall?.copyWith(
                                color: theme.colorScheme.onSurfaceVariant,
                              ),
                            ),
                        ],
                      ),
                    ),
                  ],
                ),
                if (description.isNotEmpty) ...[
                  const SizedBox(height: 8),
                  Text(
                    description,
                    style: theme.textTheme.bodySmall,
                    maxLines: 3,
                    overflow: TextOverflow.ellipsis,
                  ),
                ],
                if (community.relays.isNotEmpty) ...[
                  const SizedBox(height: 10),
                  _relays(context, theme, l),
                ],
                const SizedBox(height: 10),
                Row(
                  children: [
                    UserAvatar(
                      pubkey: community.inviter,
                      profile: inviterProfile,
                      radius: 12,
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Text(
                        '${l.discoverInvitedBy} ${inviter.name}',
                        style: theme.textTheme.bodySmall?.copyWith(
                          color: theme.colorScheme.onSurfaceVariant,
                          fontWeight: inviter.placeholder
                              ? FontWeight.normal
                              : FontWeight.w600,
                        ),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 12),
                SizedBox(
                  width: double.infinity,
                  child: joined
                      ? FilledButton.tonalIcon(
                          key: Key('discover-open-${community.linkSigner}'),
                          onPressed: onOpen,
                          icon: const Icon(Icons.login, size: 18),
                          label: Text(l.open),
                        )
                      : FilledButton.icon(
                          key: Key('discover-join-${community.linkSigner}'),
                          onPressed: joining ? null : onJoin,
                          icon: joining
                              ? const SizedBox(
                                  height: 16,
                                  width: 16,
                                  child: CircularProgressIndicator(
                                    strokeWidth: 2,
                                  ),
                                )
                              : const Icon(Icons.group_add, size: 18),
                          label: Text(l.join),
                        ),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  /// _banner shows the community banner (only called when one is present).
  Widget _banner() {
    return AspectRatio(
      aspectRatio: 3,
      child: FutureBuilder<Uint8List?>(
        future: CommunityMediaCache.load(community.banner),
        builder: (context, snapshot) {
          final bytes = snapshot.data;
          if (bytes == null) return const SizedBox.shrink();
          return Image.memory(
            bytes,
            fit: BoxFit.cover,
            gaplessPlayback: true,
            errorBuilder: (_, _, _) => const SizedBox.shrink(),
          );
        },
      ),
    );
  }

  Widget _icon() {
    const size = 44.0;
    final radius = BorderRadius.circular(size * 0.32);
    final seed = community.community.isNotEmpty
        ? community.community
        : community.linkSigner;
    if (community.icon == null) {
      return HexPatternPlaceholder(
        seed: seed,
        size: size,
        borderRadius: radius,
      );
    }
    return FutureBuilder<Uint8List?>(
      future: CommunityMediaCache.load(community.icon),
      builder: (context, snapshot) {
        final bytes = snapshot.data;
        if (bytes == null) {
          return HexPatternPlaceholder(
            seed: seed,
            size: size,
            borderRadius: radius,
          );
        }
        return ClipRRect(
          borderRadius: radius,
          child: Image.memory(
            bytes,
            width: size,
            height: size,
            fit: BoxFit.cover,
            gaplessPlayback: true,
            errorBuilder: (_, _, _) => HexPatternPlaceholder(
              seed: seed,
              size: size,
              borderRadius: radius,
            ),
          ),
        );
      },
    );
  }

  Widget _relays(BuildContext context, ThemeData theme, AppLocalizations l) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          l.discoverRelays,
          style: theme.textTheme.labelSmall?.copyWith(
            color: theme.colorScheme.onSurfaceVariant,
          ),
        ),
        const SizedBox(height: 4),
        Wrap(
          spacing: 6,
          runSpacing: 6,
          children: [
            for (final relay in community.relays)
              Container(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
                decoration: BoxDecoration(
                  color: theme.colorScheme.surfaceContainerHighest,
                  borderRadius: BorderRadius.circular(8),
                ),
                child: Text(
                  _relayHost(relay),
                  style: theme.textTheme.labelSmall,
                ),
              ),
          ],
        ),
      ],
    );
  }
}

/// _relayHost renders a relay URL as its bare host for a compact chip.
String _relayHost(String relay) {
  final uri = Uri.tryParse(relay);
  if (uri != null && uri.host.isNotEmpty) return uri.host;
  return relay.replaceFirst(RegExp('^wss?://'), '');
}
