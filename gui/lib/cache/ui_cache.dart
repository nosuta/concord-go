import 'package:concord/data/concord_data.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/message_text.dart';

/// clearUiCaches drops every process-scoped GUI cache: the repository layer
/// (ConcordData) and the static media/reference/mention-label caches.
///
/// Call it on logout, account switch, or an engine rebuild. The repositories and
/// caches are static so they outlive the widgets; without this a new account
/// would read the previous account's communities, channels, or resolved media.
void clearUiCaches() {
  ConcordData.clear();
  CommunityMediaCache.clear();
  ReferencePreviewCache.clear();
  MentionLabelCache.clear();
}
