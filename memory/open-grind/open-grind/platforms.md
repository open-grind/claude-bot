# Platforms

- On an app origin change update every guard: `is_app_url`, CSP hosts, the opener deny list, the Facebook OAuth window, the Safe Browsing allowlist and e2e-live `appOrigin`.
- Keep the Tauri identifier `org.opengrind`, which names the data directory; macOS and iOS use `org.opengrind.app`.
- Select the Play build only with `OPEN_GRIND_STORE=play` (`isPlayBuild()`); on Play, link add-on installs to docs, never an APK.
- Rename APKs in `ci/android-outputs.sh`, not Gradle.
- Launch activities through `launchForResult`, never `startActivityForResult`, whose single callback strands overlapping launches.
- Extend `TauriActivity` for webview activities, and initialize ndk-context only in `OpenGrindApplication.onCreate`.
- Add bridge methods to an existing `addJavascriptInterface` object, as neutral platform queries.
- Flag shared code that uses `#[cfg(desktop)]`-only items; only the Android CI job catches it.
- Don't commit the build's whitespace rewrite of the android-fs block in `AndroidManifest.xml`.
- Keep `UIApplicationSupportsMultipleScenes` true on iOS, and compile the updater and add-on installer out.
- Default `__NV_DISABLE_EXPLICIT_SYNC=1` only when unset, and never default `WEBKIT_DISABLE_DMABUF_RENDERER`.
- Handle Windows toast clicks through the COM activator, not `ToastNotification.Activated`.
- Limit OAuth webviews to `ALLOWED_SCHEMES`, check state, and match both `CloseRequested` and `Destroyed`.
