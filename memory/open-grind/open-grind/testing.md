# Testing

- Never add `data-testid`; select by `getByRole`, then `data-slot`.
- Opt specs that import or route `/src/` modules into the dev server with `test.use({ baseURL: DEV_SERVER_URL })`.
- Prove a new test or CI gate fails when its invariant breaks.
- Make mocked app singletons reactive in component tests.
- Don't loosen assertions for failures seen only under CPU load.
- Don't assert absence with `toHaveCount(0)`, which waits out toasts; snapshot `count()` after a barrier.
- Assert on output only the real demo handler produces; `demoRoute` ends in a catch-all `ok({})`.
- In demo e2e, prove persistence by client-side navigation; `goto` and `reload` reset state.
- Drive gestures with trusted input (`TrustedTouch`, `trackpadSwipe`, `page.mouse.wheel`), never synthetic events.
- Press `ControlOrMeta+k`, and bound every `waitFor()`.
- Detect deferred images by `src === TRANSPARENT_PIXEL`.
- Click only in-viewport links in scroll-sensitive tests.
- Require a hardware pass for trackpad, snap and rubber-band changes.
- Persist shim data that must survive a reload with `installPersistentAppData` or `seedPreferences`, and install `page.clock` only after the app boots.
