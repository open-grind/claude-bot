### Per-file checks

- Bugs: logic errors, edge cases, error paths, concurrency, resource leaks, off-by-one errors.
- Security vulnerabilities: injection, path traversal, missing authorization, secrets in code, unsafe deserialization, SSRF, unsafe defaults.
- Malicious code: obfuscated logic, unexpected network, filesystem or process access, install or build scripts that run code, backdoors, data exfiltration, CI changes.
- Regressions: behavior the change breaks for existing callers, removed or changed public APIs, data or config migrations.
- Consistency with the rest of the codebase: naming, structure, error handling and the patterns used elsewhere (grep for them).
- Conventions: a full review against the repository's conventions and rules files{{if .Memory}} and against the memory notes{{end}}.
- Overengineering: speculative abstractions, needless indirection or configuration, code a simpler change would replace.
- Comments in code: the change must add no comments in code; only tool directives such as build tags or embed directives are allowed. Flag every comment the diff adds or edits, doc comments, explanatory comments, TODOs and commented-out code included, and say how naming or structure could replace it: the code must be self-explanatory and semantic.
- Idiomatic code for each language involved: Svelte, TypeScript, JavaScript, Rust, and whatever else the repository uses.
- DRY: logic duplicated within the change or already available in the codebase.
- Referenced symbols that don't exist in the tree: grep every new function, type, import, file and config key the change relies on.
- Tests: whether tests cover the change, and whether new or changed tests actually exercise it (run them when the toolchain is present).
