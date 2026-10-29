# UI

- Use title case only for names (headings, tabs, badges, filter names, options) and sentence case for buttons, menu items, links, error titles and prose.
- Use curly quotes, `…` and a closed en dash for ranges; end each sentence of a multi-sentence message with a period; no we, us, our or please.
- On the i18n branch, put display names and user content under `translate="no"`.
- Pick "Tap" or "Click" by input method, not platform.
- Call add-ons by their names ("Google OAuth app", "reCAPTCHA helper"), never "companion app"; say "install" for first installs.
- Show a spinner only on a button running a user-started action; background loading stays grayed out.
- Disable a busy AlertDialog footer with `<fieldset disabled={busy} class="contents">`, and ignore Escape and Back while busy by keeping `dismissOnBackGesture` active on `open` with a no-op dismiss.
- Use `ResponsiveDialog`, not a raw Drawer, without a second `dismissOnBackGesture`.
- Keep toasts tappable over modals (`exemptToastsFromDismissal`); never `interactOutsideBehavior: 'ignore'`.
- Set settings toggles optimistically and revert only on failure.
- Never cancel `contextmenu` globally; go through `block-native-menu.ts`.
- Play haptics only through `playHaptic(kind)`; no `navigator.vibrate` or `tauri-plugin-haptics`.
- Under reduced motion make push, pop, commit and cancel instant but keep the back preview following the finger.
- Fire explicit `longPress` haptics for long presses; WebView haptics are off.
