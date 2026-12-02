import 'package:material_ui/material_ui.dart';

import 'app_localizations.dart';

/// The delegates every `MaterialApp` in the app should use.
///
/// material_ui widgets resolve material_ui's own [MaterialLocalizations] and
/// [CupertinoLocalizations] types, which the `flutter_localizations` delegates
/// in [AppLocalizations.localizationsDelegates] cannot provide. Without the
/// library delegates a non-English locale falls back to en_US for Material's
/// own strings (and flutter_test reports a missing-delegate error). Keeping
/// this list here lets the app and its tests stay on the same configuration.
const List<LocalizationsDelegate<dynamic>> appLocalizationsDelegates =
    <LocalizationsDelegate<dynamic>>[
      AppLocalizations.delegate,
      ...GlobalMaterialLocalizations.delegates,
    ];
