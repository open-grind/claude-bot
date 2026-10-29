# Docs and repository layout

- Write READMEs for contributors: about 40 lines of plain sentences in sections.
- Put a tool-enforced rule in the tool's error message, not a doc list, and translator guidance in Weblate.
- Pipe-align Markdown tables; Prettier skips `/src-tauri`, `/docs`, `/contrib` and `KEYS.md`, so align those by hand.
- Wrap placeholders such as `<name>` in backticks in docs Markdown; a raw tag breaks the VitePress build.
- Use a bare Markdown image for README screenshots; Forgejo strips `<picture>`.
- Keep root config files at the root and don't move or rename GOVERNANCE.md, LICENSE, KEYS.md or BUILDING.md; tools and published links rely on them. Keep KEYS.md in `.prettierignore`.
- Keep PGP out of BUILDING.md and release notes; minisign signs release artifacts.
