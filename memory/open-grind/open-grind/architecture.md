# Architecture

- Keep all HTTP in Rust behind `invoke`; the frontend makes no fetch, XHR or WebSocket calls and loads no remote code.
- Keep grindr.rs transport-only: endpoint paths, query params, part names and zod response schemas live in the JS API layer, and src-tauri commands stay endpoint-agnostic. Decide signed paths app-side (`requires_device_signature`).
- Never build auth on the grindr crate's bare `refresh_token()`, which takes no lock.
- Keep error classification in the grindr crate and all user-facing copy in the frontend (`summarizeServerMessage`); no classifier in src-tauri.
- Never delete an unreferenced endpoint wrapper in `src/lib/api/**` or its schema; drop the call and say the wrapper is now unreferenced.
- Document Grindr server behavior in `docs/lib/openapi.json` and a test named after it, never in a code comment.
- Put a module in `$lib` only if two route subtrees use it or it mounts app-globally; otherwise colocate it under `src/routes/`.
- Mirror the OpenAPI tag tree in `src/lib/api/` and `src/lib/model/`, with no `api/index.ts` barrel; `$lib/model` imports only `$lib/model` and zod.
- Place components in `ui/`, `shared/`, `feedback/` or a feature folder; native bridges go in `$lib/platform/`, pure helpers in `$lib/util/`.
- Use `Generation` for stale-response guards instead of ad-hoc counters.
- Prefer one function keyed by a field (`getConversation({ id })`) over several name-keyed variants.
- Split files nearing 200 lines into submodules, except the core chat state modules.
- Gate demo code on build-time `OPEN_GRIND_DEMO=1`; demo mode is only the Playwright harness, so add no web-only product paths.

## Platforms

- Name every platform in each branch: `cfg(target_os = "android")`, `cfg(target_os = "ios")`, `cfg(mobile)`, `cfg(desktop)` or `any(...)`, never `not(target_os = "android")`, which silently hands iOS the other branch; in TypeScript use an exhaustive `currentPlatform()` switch.
- Call `@tauri-apps/plugin-os` only through `src/lib/platform/os.ts`; a bare `platform()` crashes outside Tauri.
- Bump the WebView floor in `src-tauri/src/lib.rs`, Gradle `MIN_SUPPORTED_WEBVIEW_MAJOR` and the `src/app.html` probe together, and keep that probe parseable on old engines.

## State and errors

- Never blank a non-empty screen on a failed refresh: keep the data, show a retryable toast, and refresh caches with `FetchCache.refetch`, never invalidating first.
- Show Retry whenever `onRetry` is given; `error.retryable` governs only automatic retry.
- Check `isAccountEpochCurrent` before writing a cache after an await, and don't use state captured before an await after it.
- Never map `SessionStale` to `NotLoggedIn`, which signs the user out.
- Route every sign-out through `signOut()`, which navigates and then clears state; never reload the webview. Delete credentials before rotating the device identity.
- Surface account restrictions on every sign-in path through `showAccountRestriction`.
- Parse account status only through `asAccountStatusError`; switch bans on `BanInfo.kind`, never show the server's free-text `reason`, and never stack account-status popups.

## Rust

- Access the keychain only through `storage::entry()` (`KEYRING_LOCK`, never nested); name process-wide locks `*_LOCK`, taken via `fn exclusive()`.
- Never rewrite another app's legacy macOS keychain item in place; it resets the partition and locks every app out.
- Clone a tokio `watch::Ref` before matching on it; a borrowed scrutinee holds the lock for the whole match.
- Add `DeviceInfo` fields last with `#[serde(default)]`; it is positional msgpack.
- Wrap every `extern "system"` JNI export in `catch_unwind`; an unwind across it aborts the process.
