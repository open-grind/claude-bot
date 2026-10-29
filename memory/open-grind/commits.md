# Commits

- Write subjects symptom-first: a fix reads "Fix <what the user saw> (fixes #N)", other changes name the visible result, never only the mechanism.
- Close one issue per commit; when a commit can't be split, repeat the keyword: "(closes #1, closes #2)".
- Fold fixes for unmerged work into the commit that introduced the bug instead of adding follow-up or revert commits; land cross-cutting cleanups as themed commits on top.
- Keep every commit building and passing checks, so bisect works.
- Treat a commit as unsigned unless Forgejo's PR commit verification reports `verified: true`; a valid signature from a key not on the contributor's account doesn't count.
