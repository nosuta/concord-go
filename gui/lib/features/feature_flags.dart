/// Feature gates for workspaces temporarily retired from the UI.
///
/// The Discover directory, the Inbox/DM workspace, and the DM relay setting are
/// still fully implemented behind these flags. Flip the relevant one to `true`
/// to restore its rail entry, workspace, and settings field without reverting
/// any code. Tests flip them on to keep exercising the preserved
/// implementations and reset them in tearDown.
bool discoverFeatureEnabled = false;
bool inboxFeatureEnabled = false;
