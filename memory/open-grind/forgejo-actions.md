# Forgejo Actions

- Give every `workflow_dispatch` input an explicit `type:`; Forgejo rejects inputs without one.
- Use `!cancelled()` plus explicit result checks instead of `always()`, which Forgejo skips on canceled runs.
- Use only `vars` and `matrix` in `runs-on`; it is evaluated server-side, where `forgejo.*` and `github.*` are empty.
- Don't expect names built from `run_id` to match UI run numbers; `run_id` is instance-global.
- Name secrets after their consumer, never a vendor SDK's native env variable, which the SDK may pick up silently.
- Give transport artifacts `retention-days: 1`; Forgejo has no artifact list or delete API.
- Exclude paths with `!` entries under `paths`, never `paths-ignore`.
