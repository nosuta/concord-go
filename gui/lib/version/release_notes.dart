/// ReleaseNote is one bundled app-update entry shown in the Inbox system row.
/// Release notes ship with the app (no relay or server fetch); update this list
/// by hand with each release.
class ReleaseNote {
  const ReleaseNote({
    required this.version,
    required this.date,
    required this.changes,
  });

  final String version;
  final String date;
  final List<String> changes;
}

/// kReleaseNotes is the bundled update history, newest first.
const List<ReleaseNote> kReleaseNotes = <ReleaseNote>[
  ReleaseNote(
    version: 'latest',
    date: '2026-09-28',
    changes: <String>[
      'Inbox added: NIP-17 direct messages (conversations, requests, mute, block)',
      'Relay settings are published and synced as NIP-65 (10002) and NIP-17 (10050)',
      'Inbox, Outbox, and DM relay sets in settings',
    ],
  ),
];
