# grindr-google-oauth-webextension

- Keep one manifest per target: `firefox/` (MV2), `chrome/` (MV3) and `geckoview/` (MV2 built-in), with shared code in `shared/`; bump all three versions together.
- Put `nativeMessaging` and `geckoViewAddons` only in `geckoview/manifest.json`, so AMO, Fenix and the Chrome store can install the others.
- Keep `build.sh` plain bash and the sources plain JavaScript.
- Detect the GeckoView built-in from the manifest's `geckoViewAddons` permission, never the OS or `getPlatformInfo()`; Firefox for Android must behave like desktop.
- Use `api.action || api.browserAction`, answer `onMessage` with `sendResponse` plus `return true`, and use `api.storage.session` only when it exists.
- Precede every `oklch()` with a hex fallback and stay within ES2020. `gis-core.js`, `oauth-ui.js` and `oauth-ui.css` must also run at open-grind's WebView floor (Chromium 111, WebKitGTK 2.42, Safari 16).
- Never navigate a tab to an extension page; Chrome incognito blocks it, so render the token in the sign-in tab.

## OAuth

- The Chrome build loads no remote code: `chrome/overrides/shared/gis-core.js` hand-rolls the token request and is overlaid on Chrome only; both variants expose the same `window.__grindrGis`.
- Accept only `postMessage` events from `https://accounts.google.com` whose id and clientId match the request.
- Ignore page result messages until the UI is `mounted`, or an unarmed tab can render a forged token.
- Don't use the identity API or `launchWebAuthFlow`; GeckoView lacks it and the client has no registered redirect URI.
- Recognize a sign-in tab from the background's armed-tab state, never a URL marker; `window.stop()` there is best-effort only.
