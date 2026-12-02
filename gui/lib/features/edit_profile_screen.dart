import 'package:material_ui/material_ui.dart';
import 'package:image_picker/image_picker.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/blossom_media.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';

/// EditProfileScreen edits one account's kind-0 metadata (NIP-01): display
/// name, username, bio, avatar, NIP-05, and the NIP-24 bot flag.
///
/// It is opened from the account sheet, publishes through
/// [ConcordApi.publishProfile], and pops with the [Profile] the engine cached
/// so the caller can repaint the account header without a refetch. Empty fields
/// clear their key on the published event.
class EditProfileScreen extends StatefulWidget {
  const EditProfileScreen({
    super.key,
    required this.api,
    required this.account,
    this.profile,
  });

  final ConcordApi api;

  /// Account public key (hex) whose profile is edited.
  final String account;

  /// Known metadata, used to seed the form.
  final Profile? profile;

  @override
  State<EditProfileScreen> createState() => _EditProfileScreenState();
}

class _EditProfileScreenState extends State<EditProfileScreen> {
  late final TextEditingController _displayName = TextEditingController(
    text: widget.profile?.displayName ?? '',
  );
  late final TextEditingController _name = TextEditingController(
    text: widget.profile?.name ?? '',
  );
  late final TextEditingController _about = TextEditingController(
    text: widget.profile?.about ?? '',
  );
  late final TextEditingController _picture = TextEditingController(
    text: widget.profile?.picture ?? '',
  );
  late final TextEditingController _nip05 = TextEditingController(
    text: widget.profile?.nip05 ?? '',
  );
  late bool _bot = widget.profile?.bot ?? false;

  bool _busy = false;
  bool _uploading = false;
  // _loading hides the form while the engine resolves metadata the caller did
  // not already hold: saving an empty draft would otherwise clear the account's
  // real name, bio, and avatar.
  late bool _loading = widget.profile == null;

  @override
  void initState() {
    super.initState();
    // Repaint the avatar preview as the URL field is edited.
    _picture.addListener(_onPictureChanged);
    if (widget.profile == null) _resolveInitial();
  }

  /// _resolveInitial fills the form from the engine when the caller did not
  /// already hold the metadata. A miss leaves the fields empty, which is the
  /// same state as an account with no profile.
  Future<void> _resolveInitial() async {
    try {
      final profiles = await widget.api.profiles(
        pubkeys: <String>[widget.account],
      );
      final profile = profiles[widget.account];
      if (!mounted) return;
      setState(() {
        if (profile != null) {
          _displayName.text = profile.displayName;
          _name.text = profile.name;
          _about.text = profile.about;
          _picture.text = profile.picture;
          _nip05.text = profile.nip05;
          _bot = profile.bot;
        }
        _loading = false;
      });
    } catch (_) {
      if (mounted) setState(() => _loading = false);
    }
  }

  void _onPictureChanged() {
    if (mounted) setState(() {});
  }

  @override
  void dispose() {
    _picture.removeListener(_onPictureChanged);
    _displayName.dispose();
    _name.dispose();
    _about.dispose();
    _picture.dispose();
    _nip05.dispose();
    super.dispose();
  }

  /// _preview is the avatar shown above the fields; it tracks the live picture
  /// URL so a typed or uploaded avatar appears immediately.
  Profile get _preview => Profile(
    pubkey: widget.account,
    name: _name.text.trim(),
    displayName: _displayName.text.trim(),
    about: _about.text.trim(),
    picture: _picture.text.trim(),
    nip05: _nip05.text.trim(),
    bot: _bot,
  );

  String _mimeFor(String name) {
    final dot = name.lastIndexOf('.');
    if (dot < 0) return 'application/octet-stream';
    final mime = mimeFromExt(name.substring(dot + 1));
    return mime.isEmpty ? 'application/octet-stream' : mime;
  }

  /// _pickAvatar uploads the selected image to Blossom and fills the avatar URL.
  /// The upload is unencrypted because kind-0 "picture" is a plain URL every
  /// Nostr client must be able to load, unlike encrypted chat/community media.
  Future<void> _pickAvatar() async {
    final l = AppLocalizations.of(context);
    final XFile? selected;
    try {
      selected = await ImagePicker().pickImage(source: ImageSource.gallery);
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(l.attachFailed('$error'))));
      }
      return;
    }
    if (selected == null || !mounted) return;
    final file = selected;
    setState(() => _uploading = true);
    try {
      final bytes = await file.readAsBytes();
      final mime = file.mimeType ?? _mimeFor(file.name);
      final ref = await widget.api.uploadMedia(
        contentType: mime,
        data: bytes,
        encrypt: false,
      );
      if (!mounted) return;
      setState(() => _picture.text = ref.url);
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.attachFailed('$error'))));
    } finally {
      if (mounted) setState(() => _uploading = false);
    }
  }

  /// _save publishes the edited metadata, pops with the cached profile, and
  /// leaves the form open on failure so the input is not lost.
  Future<void> _save() async {
    if (_busy || _loading) return;
    setState(() => _busy = true);
    final l = AppLocalizations.of(context);
    try {
      final profile = await widget.api.publishProfile(
        account: widget.account,
        name: _name.text.trim(),
        displayName: _displayName.text.trim(),
        about: _about.text.trim(),
        picture: _picture.text.trim(),
        nip05: _nip05.text.trim(),
        bot: _bot,
      );
      if (!mounted) return;
      Navigator.of(context).pop(profile);
    } catch (error) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(SnackBar(content: Text(l.saveFailed('$error'))));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Scaffold(
      appBar: AppBar(
        title: Text(l.editProfile),
        actions: [
          TextButton(
            key: const Key('edit-profile-save'),
            onPressed: _busy || _uploading || _loading ? null : _save,
            child: _busy
                ? const SizedBox(
                    width: 16,
                    height: 16,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  )
                : Text(l.save),
          ),
          const SizedBox(width: 8),
        ],
      ),
      body: _loading
          ? LoadingStatus(label: l.loadingProfile)
          : ListView(
              padding: const EdgeInsets.all(16),
              children: [
                Row(
                  children: [
                    UserAvatar(
                      pubkey: widget.account,
                      profile: _preview,
                      radius: 40,
                    ),
                    const SizedBox(width: 16),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          OutlinedButton.icon(
                            key: const Key('edit-profile-avatar'),
                            onPressed: _busy || _uploading ? null : _pickAvatar,
                            icon: const Icon(Icons.image_outlined, size: 18),
                            label: Text(
                              _uploading ? l.uploadingMedia : l.changeAvatar,
                            ),
                          ),
                          if (_picture.text.trim().isNotEmpty)
                            TextButton(
                              key: const Key('edit-profile-avatar-remove'),
                              onPressed: _busy
                                  ? null
                                  : () => setState(() => _picture.clear()),
                              child: Text(l.removeImage),
                            ),
                        ],
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 24),
                TextField(
                  key: const Key('edit-profile-display-name'),
                  controller: _displayName,
                  textCapitalization: TextCapitalization.words,
                  decoration: InputDecoration(
                    labelText: l.profileDisplayName,
                    border: const OutlineInputBorder(),
                  ),
                ),
                const SizedBox(height: 16),
                TextField(
                  key: const Key('edit-profile-name'),
                  controller: _name,
                  decoration: InputDecoration(
                    labelText: l.profileName,
                    border: const OutlineInputBorder(),
                  ),
                ),
                const SizedBox(height: 16),
                TextField(
                  key: const Key('edit-profile-about'),
                  controller: _about,
                  minLines: 3,
                  maxLines: 6,
                  textCapitalization: TextCapitalization.sentences,
                  decoration: InputDecoration(
                    labelText: l.profileAbout,
                    alignLabelWithHint: true,
                    border: const OutlineInputBorder(),
                  ),
                ),
                const SizedBox(height: 16),
                TextField(
                  key: const Key('edit-profile-picture'),
                  controller: _picture,
                  keyboardType: TextInputType.url,
                  decoration: InputDecoration(
                    labelText: l.profilePicture,
                    hintText: l.profilePictureHint,
                    border: const OutlineInputBorder(),
                  ),
                ),
                const SizedBox(height: 16),
                TextField(
                  key: const Key('edit-profile-nip05'),
                  controller: _nip05,
                  keyboardType: TextInputType.emailAddress,
                  decoration: InputDecoration(
                    labelText: l.profileNip05,
                    hintText: 'name@example.com',
                    border: const OutlineInputBorder(),
                  ),
                ),
                const SizedBox(height: 8),
                SwitchListTile(
                  key: const Key('edit-profile-bot'),
                  contentPadding: EdgeInsets.zero,
                  value: _bot,
                  onChanged: _busy
                      ? null
                      : (value) => setState(() => _bot = value),
                  title: Text(l.profileBot),
                  subtitle: Text(
                    l.profileBotHelp,
                    style: theme.textTheme.bodySmall,
                  ),
                ),
              ],
            ),
    );
  }
}
