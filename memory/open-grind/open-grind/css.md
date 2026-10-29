# CSS

- Write Tailwind utilities inline, with no single-use `@apply`, and hoist class strings into `cn()` or `tv()`, never a plain const; lint can't see either.
- Review arbitrary-value classes in `src/lib` by hand; the restricted-classes lint covers only `src/routes`.
- Reference raw tokens (`var(--primary)`); no `--color-*` variable exists at runtime.
- Declare layout tokens on `:root` alone, never `body`, and include `var(--bar-content-gap)` in anything placed from bar heights.
- Scope app-wide selectors at `html` or `body`, never the app root; overlays portal to `document.body`.
- Key `:global` overrides of third-party CSS to an instance class (`.pswp--profile-carousel`); a component's `:global` block leaks into other routes.
- Style hover with `hover:` or `can-hover:`, never raw `@media (hover: hover)` or bare `:hover`, and keep an ungated keyboard path (`focus-visible:`).
- Stack overlays with the `--z-index-*` layers (modal < drop < toast < popover < safe-area).
- Precede every `mask-image` with `-webkit-mask-image`; the Android floor drops unprefixed masks.
- Never put two font-weight utilities on one element, pass `data-slot` to a shadcn component, or style `img::before`.
- Give translucent `--bd-veil` surfaces the `scrim` class and glass fallbacks a background color, so content stays legible without blur.
- Unmount or stop infinite animations while they show nothing.
- Use `edgeGap()` for scroll-edge checks and never multiply an index by a ResizeObserver size; fractional DPR adds rounding noise.

## Blur

- Keep per-mode blur values in `src/layout.css` attribute maps, never `[data-backdrop-blur="max"]`, applied with `backdrop-filter-(--bd-*)`.
- Never put `will-change`, opacity animations or transitions on an ancestor of a backdrop-filter element.
- Keep grid chips on the baked `Frost` blur; live backdrop-filter on per-tile chips halves scrolling frame rate.
- Size SVG filter regions to the smallest multiple covering 3σ; WebKit paints them on the CPU.
