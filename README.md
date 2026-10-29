# Open Grind @claude

Claude bot assisting with work on git.opengrind.org

Answers `@claude <command>` comments by collaborators with write access on issues and pull requests in Open Grind public repositories:

- `@claude summarize`, `@claude tldr`: summarizes the comment you link, quote or reply to, or else the whole thread
- `@claude review`, `@claude check`: reviews the pull request
- `@claude help`, or simply `@claude`: lists the commands
- anything else: answers a question about the thread and its code

## Reviews

1. Four reviewers (correctness, security, conventions, tests) check the diff in parallel. Pull requests over 1,500 changed lines are split by directory into up to 3 shards, each checked by all four.
2. A synthesis re-verifies every finding, checks the description, the commits and conflicts with the base branch, and posts one review with inline comments.

Conventions come from `CLAUDE.md`, `.claude/rules/*.md`, `REVIEW.md`, `CONTRIBUTING*`, linter and formatter configs and the memory notes.

A later review re-checks the earlier requests of the bot, the requester and official reviews against the head.

## Setup

[The unit](deploy/forgejo-claude.service) loads these from `/etc/forgejo-claude/credentials`:

- `bot-token`: the bot account's token with the scopes `public-only`, `write:issue`, `write:repository`, `read:user`
- `anthropic-api-key`
- `webhook-secret`: the secret of the open-grind organization webhook on Issue and Pull request comments

The bot serves `POST /webhook` on `/run/forgejo-claude.sock`, and `/healthz` and `/metrics` on `/run/forgejo-claude-ops.sock`, which [the socket units](deploy/) hand it under systemd; otherwise it creates its own listeners.

### Memory

`memory/` holds notes for Claude (`*.md`, `*.txt`), built into the binary and sent with every review and question:

```
memory/style.md                   every repository
memory/open-grind/review.md       every repository of open-grind
memory/open-grind/greedy/bot.md   open-grind/greedy
```

## Development

```sh
make check        # gofmt, go vet, staticcheck, go test, go test -race
make integration  # end-to-end test against Forgejo 17 in Docker
make release      # dist/forgejo-claude-linux-amd64 and -arm64
```

Against a local Forgejo: set `CREDENTIALS_DIRECTORY`, override `forgejoURL` in `internal/config` with `-ldflags -X` and pick the listeners with `serve --webhook-socket <addr> --ops-socket <addr>` (a unix socket path or host:port).

`serve --smoke` starts with random in-memory credentials, contacts neither Forgejo nor Anthropic and runs no jobs, for smoke tests.
