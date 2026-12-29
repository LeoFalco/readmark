# Contributing

## Language

This project is open to international contributors, so everything in the repository is written in English:

- code, including identifiers and user-facing strings;
- comments and docstrings;
- commit messages;
- pull request titles and descriptions, issues and review comments.

The spell check in `npm run preflight` uses an English dictionary only, so Portuguese (or any other language) in the code fails the check.

## Before opening a pull request

1. Run `npm install` once, then `npm run preflight`. It checks spelling, Markdown, and the local Go programs, the bridge and the MCP server (`go vet`, `go test -race`, staticcheck). It fails if the test coverage of either program drops below 90%.
2. If you changed Readmark, run `go test ./cmd/... ./internal/...`. The tests need Postgres: `scripts/test-db.sh` starts one.
3. Fill in the pull request template.
4. Merge with rebase.

## Comments

A comment explains why the code does something, not what it does. Delete comments that restate the code, and do not record the history of a change in a comment: that belongs in the commit message.
