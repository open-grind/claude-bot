# Navigation and scrolling

- Use `BackLink` for every Back control; a plain `<a href>` pushes history and loops.
- Leave a screen with `returnTo(parent)`, not `goto(parent, { replaceState: true })`, and deleted pages through `leaveDeletedPages`.
- Route tab taps through `traverseBackTo(pathname)` with exact matches; tab switches stay instant.
- Give new sections URLs under their tab's root path; stack rules match on prefixes.
- Call `preventDefault()` on `href="#..."` clicks; a followed hash link swallows the next Back.
- Opt overlays into Android Back with `dismissOnBackGesture`.
- Don't add an app-drawn edge swipe-back, which eats the system gesture, or View Transitions for stacks.
- Keep pagers native scroll-snap; never re-snap during momentum or change pane DOM mid-swipe on WebKit.
- Set `touch-action` on the hit target, and never `setPointerCapture` for touch.
- Never detect trackpad gesture end with a wheel timer; use `scrollend` or `ScrollGestureState`.
- Build pull-to-refresh as wrapper, `overscroll-contain` scroller and `min-h-overscrollable` content, with `DataRefreshControl` as an overlay sibling.
- Keep root and body at `overscroll-behavior: none`, and never synthesize an overscroll band from wheel events.
- Decide a touchmove listener's passivity at touchstart; Chromium caches it per gesture.
- Root IntersectionObservers in nested scrollers at `nearestScrollableAncestor(node)`.
- Re-pin to the bottom on padding growth only if already at the floor.
