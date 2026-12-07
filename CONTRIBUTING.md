# Contributing

## Language

This project is open to international contributors, so everything in the repository is written in English:

- code, including identifiers and user-facing strings;
- comments and docstrings;
- commit messages;
- pull request titles and descriptions, issues and review comments.

The spell check in `npm run preflight` uses an English dictionary only, so Portuguese (or any other language) in the code fails the check.

## Before opening a pull request

1. Run `npm install` once, then `npm run preflight`. It checks spelling, Markdown, the Go bridge (`go vet`, `go test`, staticcheck) and the Python MCP server (pyright, pytest). It fails if the test coverage of either package drops below 90%.
2. Fill in the pull request template.
3. Merge with rebase: the repository does not allow merge commits or squash merges.

## Comments

A comment explains why the code does something, not what it does. Delete comments that restate the code, and do not record the history of a change in a comment: that belongs in the commit message.
