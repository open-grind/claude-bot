# Chat, lists and push

- Dedupe chat events by `messageId` and track seen messages as an id set, never by timestamp.
- Never mutate `msg.timestamp` or write `Date.now()` into inbox ordering fields.
- Move read markers only forward through `#advanceLastRead()`.
- Don't use the global reconciler for desktop read-sync; it runs the cascade and marks the user online.
- Filter conversations server-side, sending the full `InboxFilterRequest` or no body, and don't persist filters.
- Never swallow a paging error; keep `SentinelPaging` and its always-rendered sentinel.
- Delete unsent `pending-<uuid>` messages locally; offer Unsend only on delivered ones.
- Send outbound media as `{mediaId}` through `outboundMessageSchema`; route paste, drop and keyboard images through `SendMediaDialog`.
- Give message row wrappers a block formatting context, because bubbles float, and use `wrap-anywhere` on text.
- Hide Report on the user's own messages.
- Keep loaded pages on automatic refreshes; only pull-to-refresh and a new geohash start over.
- Keep per-row state of virtualized lists in list state keyed by `profileId`; rows unmount off-screen.
- Hide retired filter values and never send them; send nothing for full-range filters.
- Don't detect blocks with `isViewable`; route hides and blocks through `EditableServerList`.
- Count the open chat as read only while the user sees it.
- Bounce the socket through `ws_reconnect`, never `set_app_active`, which also rebuilds the transport.

## Push

- Put pure push logic in `src-tauri/android-logic`, not `gen/android`.
- Enforce category toggles only in `PushNotifier.notify`.
- Unregister the push token before `sign_out`, never from `clearAccountState`.
- Withdraw delivered notifications when notifications turn off, so a stale one can't open the previous account's chat.
- Build `push_poll` changes for `aarch64-linux-android`; host tests never compile them.
