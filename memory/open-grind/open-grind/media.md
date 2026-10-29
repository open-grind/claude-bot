# Media

- Load CDN media through `proxyMediaUrl()` and `ogmedia` with the image loader's headers only, never `request_authenticated`; keep the cache in memory and clear it on sign-out.
- Advertise `Accept-Ranges: bytes`, or seeking resets to 0.
- Stream video through Rust with seeking: never buffer whole videos, transcode, remux, pass bytes through JS or open a loopback server.
- Don't bundle ffmpeg, x264 or openh264; they bring GPL and patent royalties.
- Defer images with `TRANSPARENT_PIXEL`, never `src={undefined}`, and load viewport images immediately.
- Render images through `MediaImage` or `BrokenMedia`; never retry by cache-busting a signed URL.
- Compare signed `Expires` only with server values; renew only after a 403, with a cooldown.
- Normalize every outgoing photo in `src-tauri/src/photo` with no fast path, because the re-encode strips metadata.
- Strip video metadata with in-place byte patches only.
- Never send `takenOnGrindr=true` for media not taken in the app.
- Delete profile photos on the server only through "Delete permanently…".
- Read picked bytes in Rust, never derive names from `AndroidFs.getName`, and never enable `legacy_storage_permission`.
- Build pickers from `media-sheet` components and tile menus from `MediaTileMenu`.
- Call `applyPhotoSwipeViewportSync(lightbox)` on every lightbox, and never mount a component in `contentErrorElement`.
- Play lightbox video with `VideoPlayer`, not native `controls`, which PhotoSwipe breaks.
- Check decoder-reported dimensions against the pixel budget before reading pixels; a tiny file claiming huge dimensions can hang the decode.
- On Android, answer `ogmedia` requests with `deliverable_status` within `ANDROID_ANSWER_DEADLINE`, and return intercepted streams from byte 0.

## Albums

- Model capacity as 10 photos plus 1 video (`albumRoom`), and send video `width` and `height`.
- Read limits from `maxContentSize`; never hard-code sizes or cap durations.
- Treat a 402 on upload as "album full", not a paywall.
- Offer only photos as previous uploads; the server refuses drawer videos.
- Never send `expiresAt` on unshare, and never POST `/view/content`.
