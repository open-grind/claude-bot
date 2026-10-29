# Updater and add-ons

- Keep dev origin and key overrides in `update/dev.rs` behind `#[cfg(debug_assertions)]`; release builds accept no other server or key.
- Verify every component against the single pinned minisign key; no per-component keys, and signing stays offline.
- Fetch `releases?limit=3&draft=false`, never `/releases/latest`, which 404s while every release is a prerelease; pick assets by exact name.
- Select only the newest release; a missing `.minisig` is `UpdateError::Unsigned`, with no fallback to older releases.
- Hash while streaming and never persist hasher state.
- Gate self-updates on the installing store at runtime (`InstallGate`), never a build flag, so F-Droid builds stay byte-identical.
- Send updater requests through `client.rs::get()` with no User-Agent or cookies.
- Keep automatic checks opt-in and never check an uninstalled add-on, which would disclose interest in it.
- Name add-on assets per component: per ABI with native code, one `-android.apk` without.
- Register a new add-on in `component.rs` `ALL`, `UpdatePlugin.kt`, the manifest `<queries>` and `components.ts`.
- Register every method `methods.ts` calls as a Tauri command.
- Accept only prehashed (`ED`) minisign signatures, verify the trusted comment, and require `file:` to match the artifact name derived from the tag, never the index.
- Use `app_cache_dir()` on Android, never `cache_dir()`, which is external storage.
- Serialize downloads across components and allow one install at a time.
