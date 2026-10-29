# Grindr API and schemas

- Send `displayName` and `aboutMe` only via `PUT /v3.1/me/profile`; it replaces the whole profile, so echo unedited fields back.
- `PUT /v3/me/prefs/settings` merges: send only changed keys, never read-modify-write.
- Bind profile tags and the tags filter to `/v1/tags` keys, not display text.
- Send `PUT /v4/location` before every first-page favorites cascade; distance comes from the stored location.
- Resolve profiles in parallel 30-id chunks (`GET_PROFILES_CHUNK_IDS`).
- `replyToMessageId` is WebSocket-only; a WS response failed when `(status ?? 0) >= 400`.
- UI calls `reportProfile`, which picks the endpoint and mints captchas; keep its v3.1 refile. Mint a reCAPTCHA token right before the request that spends it.
- Never re-sign media via `getSingleMessage`; it spends expiring-media views.

## OpenAPI spec

- Record every change to what a `src/lib/model` schema accepts in `docs/lib/openapi.json`, in the same commit.
- Take types from live responses or HARs, never from client code or app needs; if unverified, leave spec and model alone (no widening, no `z.coerce`).
- Add an endpoint only when a literal client route or a live capture confirms it.
- Mark a response field required only when every capture had it, with `nullable` for present-but-null; mark a request field required only when the server rejects requests without it.
- State only API facts, nothing about official-app behavior, versions or flags outside deprecation notes; hedge units known only from client code with "appears to be".
- Deprecate instead of deleting: `deprecated: true` and "Removed in the official Android client v<ver>." plus the replacement; delete only after a live 404 or 410.
- Write descriptions as type phrases ("string, optional" for optional body fields); put inline enum values and labels in the description.
- Attach `nullable` or an overriding description via `allOf: [{$ref}]`, never as `$ref` siblings.
- Name schemas semantically in view-suffixed families (`ProfileMin`, `AlbumDetails`) and write bodies `...Request`; app class names go only in `x-original-type` on WIP stubs.
- Add each new tag to root `x-sidebar-order`.
- Check merged spec changes for duplicate keys and paths; `JSON.parse` silently keeps the last.

## Zod

- Keep realtime and list parsing tolerant (`unrecognizedMessageSchema`, `arrayOfKnownVariants`), but never use `arrayOfParsableEntries` for inbox entries, views or taps.
- Keep user-editable fields raw, because a full-body PUT deletes what parsing dropped; guard display-only enums with `knownValueOr`.
- Use `serverDefault` for non-null defaults (null means absent) and `unmodeledSchema` instead of a bare `z.unknown()`, which makes the key required.
- Cast `z.enum(Object.keys(X))` to `(keyof typeof X)[]`, or it checks nothing.
- Keep message envelope ids required; an empty id collides as a list key.
