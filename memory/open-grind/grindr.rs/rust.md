# grindr.rs

- Build the crate against the grindr-api docs, not the app: no Retrofit `@Headers` or APK version references.
- Give public items one-line `///` rustdoc saying what the item is or does; never document endpoints, wire fields, headers, app internals or rationale, and write no implementation comments.
- Keep the `*.cloudfront.net` wildcard in `is_cdn_host`; signed media comes from rotating CloudFront distributions.
- When a Grindr build changes its OkHttp version, update `OKHTTP_USER_AGENT` and its pinned test assertions.

## Request signing

- Encode signing values (public key, key id, signature, nonce) as base64url without padding.
- Add no new identifier: reuse the session userId and the `L-Device-Info` deviceId, which rotate with the key.
- Scope a signing key to one account and device: refuse restoring another account's key, and clear it on sign-out and `rotate_device`.
- Retry a signed upload once on `timestamp_drift` or `nonce_replayed`; clear the key on any other signing rejection so the next upload re-registers.
- Derive `X-Timestamp` from the server clock offset in each response's `Date` header.
