<!-- Title: Conventional Commits, for example "feat: add pairing by QR code". -->

## Summary

<!-- One or two sentences: what this changes and why. -->

## What changed

<!-- The changes a reviewer should know about, grouped by area. -->

-

## Testing

<!-- Tick only what you ran. Readmark tests skip without READMARK_TEST_DATABASE_URL. -->

- [ ] `npm run preflight`
- [ ] `go test ./cmd/... ./internal/...` with `READMARK_TEST_DATABASE_URL` set
- [ ] Checked by hand (say what and where):

## Not verified

<!-- What you did not test and the risk it leaves. Write "Nothing" when it applies. -->

## Notes for deploy

<!-- Migrations, new environment variables, steps for users. Write "None" when it applies. -->
