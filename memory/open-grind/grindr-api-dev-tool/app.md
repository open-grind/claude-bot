# grindr-api-dev-tool

## Backend

- Delegate every sign-in method, token refresh and geohash override to the grindr crate; never hand-roll auth requests.
- Persist the account on every `session_receiver()` change, because refresh rotates `auth_token`; take the email from `session.email`.
- Depend on grindr from crates.io with no `[patch.crates-io]`, so Docker builds need no sibling checkout.
- Send binary bodies with `request_authenticated_bytes`, or `request_signed_bytes` for uploads that need X-Sig; change devices with `rotate_device` on the live client.
- Keep `accounts.json` plain JSON written 0600; no OS keyring.
- Gate Send on the operation's OpenAPI `security` field, not tags.
- While a sign-in is in flight, `AddAccountDialog` refuses every dismissal and resets `submitting` on open; a real abort needs a backend cancellation token.
- Give every new webview window `macos::webview_configuration()`; HTML attributes can't disable Writing Tools.

## Frontend

- Build every `/grindr-api` link with `grindrApiHref`, which percent-encodes paths containing `?`.
- Navigate with in-app keep-alive tabs, never new OS windows. Identify a tab by `{path, method}` (`?m=`), derive the active tab from the URL, and resolve the method with `canonicalMethod(path)` on every creation path.
- Keep `src/routes/grindr-api/[...path]/+page.svelte` empty; `~custom` is the reserved custom-request path.
- Take method colors from `METHOD_COLORS` and `methodColor()`.
- The window never scrolls: scroll the active panel's `[data-scroll-container]`, and scope DOM queries to the active panel because ids repeat across tabs.
- Keep the response divider hand-rolled with one localStorage-backed height for all tabs (paneforge measures hidden tabs as 0), clamped by `MIN_REQUEST_HEIGHT` in CSS and drag math; per-tab request state lives in a view-owned `RequestRunner`.
- Request-body defaults: nullable fields start null, optional fields are omitted, only required non-nullable fields get a typed blank; keep `typedBlank` separate from `blankItem`.
- `SchemaField` writes nested edits into the `$state` proxy; read the model with `$state.snapshot` or derive from it, never mirror it on `setValue`.
- Never name a local `props` in a Svelte 5 component; recurse by self-import, not `<svelte:self>`.
- `body` is `user-select: none`: grant `select-text` on region roots only, never opt back out inside a region, and put `select-none` only on edge chrome.
- Never rewrite the URL input while focused; snap it on blur. Parse with `new URL(text, API_BASE_URL)`; `parseRequestPath` returns null on a mismatch and keeps undeclared query pairs.
- Don't set `spellcheck` or `writingsuggestions` on fields; both are off on `<html>`.

## Release

- Bump versions in one commit "Bump version to vX.Y.Z" touching `package.json`, `src-tauri/Cargo.toml`, `src-tauri/tauri.conf.json` and `src-tauri/Cargo.lock`.
- Release tags are lightweight `vX.Y.Z` tags the maintainer creates; pull requests never add tags.
