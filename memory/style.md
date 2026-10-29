# Style

- Write US English everywhere: identifiers, UI strings, docs, comments and commit messages (color, behavior, canceled).
- Write dates as YYYY-MM-DD in non-localized text, and use metric units in docs, examples and defaults.
- Write new code and scripts in TypeScript as ES modules, never JavaScript, .mjs or CommonJS, unless the repository ships plain JavaScript by design.
- Use Bun (`bun install`, `bun run`, `bunx`), not Node.js, npm, yarn or pnpm; `bun.lock` is the only JS lockfile.
- Indent with tabs; where a format can't (YAML, Nix), follow `.editorconfig`.
- Fix every type, lint and format complaint instead of disabling the rule.
- No one-line wrapper functions; a helper must hold logic its name adds meaning to.
- Don't embed one language in another's file, such as shell inside a template.
- Hardcode hard constraints, make runtime values configurable, and never duplicate a value across files.

## Comments

- Write no code or test comments by default. Allow one only for a third-party bug, with a verified link to its report, or for an easy-to-miss flaw that contradicts the apparent logic.
- Before commenting, try a better name, a subfunction or a small refactor; if a comment explains a design, change the design.
- Pin a security or "why" invariant with a test whose name states it, not a comment.
- Don't comment self-explanatory constants or library defaults.
- Write surviving comments in short plain sentences: no em-dashes, no "per the spec", "rather than", "hence" or "deliberately".
- Limit config file comments to section banners, a one-line spec stating a floor, and decoding opaque values.

## Commits

- Sign every commit, rewritten history included, with a key verified on git.opengrind.org.
- Write one imperative subject line with no body; reasoning belongs in docs.
- Never attribute a commit to an AI or automation tool, in a trailer such as Co-Authored-By or in prose.

## Docs

- Keep docs and READMEs terse: facts and commands, no framing, history, narration or filler; say what the system does, not how it was proven.
- Never hard-wrap Markdown: one paragraph or list item per line.
- Don't document what did not change, and don't add tables of negative results.
