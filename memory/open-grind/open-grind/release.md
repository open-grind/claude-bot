# Release, CI and dependencies

- main carries the next version with `-dev`; never change `versionCode` on a feature branch.
- Keep each Android changelog within 500 characters, one per per-ABI versionCode, with a `ci/linux/NEWS.Debian` entry in the same commit.
- Keep the semver version; translate only the .deb Version through `deb_version()`.
- Don't flag dependency, toolchain or lockfile bumps on main as breaking reproducibility; it is checked per release tag.
- Keep `build.yml`'s pinned paths and locale, the path-prefix maps and `strip = "symbols"`; absolute paths end up in the APK.
- Sort with plain `.sort()` in build code, never `localeCompare`, which depends on the locale.
- Put build environment in `nix/`, mirrored in `ci/fdroid/build-android.sh`, not in workflows.
- Land workflow edits on both main and i18n; pull_request runs read workflows from the PR head.
- Never give a secret-reading job a `runs-on` set containing `fork`.
- Compare a red check with main at the PR's merge-base before blaming the PR.
- Never run `e2e-live/` in CI or relax its account guard.
- Weblate pull requests land as merge commits; never ask to rebase or squash them.

## Dependencies

- Regenerate credits (`bun run gen:credits`) in the same commit as any lockfile change.
- Fix transitive npm advisories with caret floors in root `overrides`, and give every advisory ignore a reason and drop condition.
- Reject unrelated `Cargo.lock` churn; move only the bumped crate and confirm with `--locked`.
- Patch crates with files in `src-tauri/patches`, never git forks or out-of-repo paths.
- Don't enable image `avif-native` or libdbus-sys `vendored`.
- Never fabricate a license or copyright holder; an unknown license fails the collector.
- Add new artwork to `ARTWORK.md`; macOS screenshots aren't CC0.
- Never bundle Gaymoji images, and show the GIPHY mark unmodified.
- Keep `tauri-plugin-devtools` behind the optional `devtools` feature, out of release builds.
- Bump the grindr crate together in Cargo.toml, Cargo.lock, the CONTRIBUTING.md User-Agent example and the credits.
