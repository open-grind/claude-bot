# Privacy and security

- Never register an own OAuth client; the project must stay unable to collect personal data. Google sign-in keeps Grindr's web client id.
- Write the user's profile only from the profile editor's Save, never at startup, sync, migration or cleanup.
- Apply `coarsenGeohash()` to every outgoing geohash, and gate timer-driven location writes on distance in meters, not string inequality.
- With `stayOnline` off, never mark the user online unattended: refresh only the shown screen on return, never on reconnects, resyncs or timers. Taps-received GETs and message sends count as presence.
- Sample GPS only while the grid is visible, and keep `stayOnline` independent of `autoUpdateLocation`.
- Load nothing from GIPHY before `giphyConsent`.
- Keep `generalAutofillEnabled` false, so WebView2 doesn't store sign-in emails.
- Describe sign-out as account anonymity, never as a fresh-install state.
- Never put secrets or nonces in notification PendingIntents; any NotificationListenerService can read them.
- Never log media URLs, whose signatures are replayable; log `host_of(url)`.

## CSP

- Keep `app.security.csp` in `src-tauri/tauri.conf.json` a single string (the map form serializes in random order) and the only CSP; never edit the gen/android copy.
- Add no remote hosts; route media through `ogmedia`.
- Keep `script-src 'self'`, `connect-src` self and ipc, `'unsafe-inline'` only in `style-src-attr`, and `frame-src 'none'`.
- Never write a directive twice; Tauri keeps the last, browsers the first.
- Don't set `dangerousDisableAssetCspModification` or inject runtime `<style>` elements; use `adoptedStyleSheets`.

## Paywall

- Never pre-check quotas; branch on the server's 402 details (`tieredFeature(error)`, `errorUrn(err)`), never the status alone.
- Keep paywall branching and copy inline at the catch site, with no per-feature module; a paywall message names the cap and says a subscription lifts it.
- Only unsend and message delivery may call `offerEntitlementBypass`; serialize the bypass's location writes through `enqueueWrite`, bound to the account epoch.
