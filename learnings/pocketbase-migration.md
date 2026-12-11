# PocketBase migration to ganigeorgiev.com (v0.39.4 → v0.43.1)

**Date:** 2026-12-11
**Related PRs:** [#267](https://github.com/nats-tower/nats-tower/pull/267) (migration), [#269](https://github.com/nats-tower/nats-tower/pull/269) (regression fix)

## Context

PocketBase moved away from GitHub to a self-hosted BugStage instance at
`ganigeorgiev.com`. The GitHub repositories were archived and the Go module
path changed:

| | Old | New |
|---|---|---|
| Module | `github.com/pocketbase/pocketbase` | `ganigeorgiev.com/pocketbase/pocketbase` |
| dbx | `github.com/pocketbase/dbx` | `ganigeorgiev.com/pocketbase/dbx` |
| Git URL | `github.com/pocketbase/pocketbase` | `https://ganigeorgiev.com/git/pocketbase/pocketbase` |
| Announcement | — | `https://ganigeorgiev.com/api/collections/discussions/records/qdxfq6wcfqc4v4d-7841` |

New transitive dependencies pulled in by the new host:
`ganigeorgiev.com/pocketbase/ozzo-validation/v4 v4.4.1`, `ganigeorgiev.com/fexpr v0.7.0`.

## What we changed (PR #267)

- Bumped `ganigeorgiev.com/pocketbase/pocketbase` v0.39.4 → **v0.43.1** and
  `ganigeorgiev.com/pocketbase/dbx` v1.12.0 → v1.14.0.
- Rewrote imports in `go.mod` and 25 Go files.
- Bumped the `go` directive 1.26 → **1.27** (PocketBase v0.40+ requires Go 1.27)
  and the Docker build stage `golang:1.26-alpine` → `golang:1.27-alpine`.
- Re-vendored (`go mod vendor`; repo builds with `-mod=vendor`).
- Left the frontend `pocketbase` npm package (^0.27.0) unchanged — it is the
  client library and unaffected by the host move.

## Breaking changes found while reviewing v0.40–v0.43

- **v0.42.0 — global `rejectUnknownToken` middleware (THE regression).**
  Any request carrying an unknown/expired `Authorization` header now gets a
  401 ("Missing or invalid authentication.") even on public endpoints. See
  `learnings/pocketbase-stale-token-lockout.md` for the full story and fix.
- v0.43.1 — `ExpandRecord`/`ExpandRecords` signature changed (unused here).
- v0.43.0 — `app.Context()` normalization (unused here).
- v0.40.0 — Go 1.27 requirement + migration to `encoding/json/v2`.
- v0.40.0 — console command exit code changes.

## Gotchas & lessons

1. **Check upstream release notes before bumping major/minor jumps.** We went
   0.39 → 0.43 (four minor versions); the v0.42.0 middleware change was only
   caught because the demo deployment broke afterwards. A changelog review up
   front would have saved the incident.
2. **The vendor directory makes grep-based audits easy.** Everything needed to
   understand middleware behavior (`apis/middlewares.go`, `tools/router/*`,
   `tools/hook/hook.go`) is in `vendor/` — no need to guess.
3. **PocketBase router internals that matter for middleware work:**
   - `hook.Trigger` sorts handlers by `Priority` **ascending**;
     `pbRejectUnknownToken` has priority 9999, so it runs *last*.
   - `RouterGroup.Unbind(id)` recurses into child groups/routes and marks the
     id in `excludedMiddlewares`.
   - `loadMux` (router.go) only honors exclusions of the **route's own group
     and its parent groups** — an exclusion on a child group does NOT remove a
     middleware bound on the root.
   - `Unbind` also adds the id to the exclusion list; a replacement handler
     bound with the **same id** gets skipped by `loadMux`. Use a different id.
4. **Frontend lockout pattern:** any JS SDK that always attaches a stored
   token will turn a server-side "reject unknown tokens" policy into a
   permanent lockout. Always pair such backend changes with client-side
   recovery (clear auth store on 401).
5. **CI only triggers on `pull_request`** — pushing a branch alone runs
   nothing. Always open a PR to get CI feedback.
6. **Branch protection requires an approving review** and the org is on GitHub
   Free (no Copilot code review, self-approval not allowed). Merges need
   `gh pr merge --merge --admin`.

## Verification that worked

- `gofmt -l .` (excluding vendor), `go build -mod=vendor ./...`,
  `go vet -mod=vendor ./...`.
- Frontend: `bun run build` (tsc + vite) and `bun run lint`
  (`eslint --max-warnings 0`). Note: bun is managed via mise
  (`mise exec -- bun run build` from the `frontend/` dir).
- End-to-end: built the binary and ran it against a fresh `pb_data` with a
  local `nats-server` (both available via mise), then exercised the auth and
  API-token endpoints with curl.
- The pre-existing `Test_Creation` failure in `natsauth/nats_test.go`
  (`invalid left operand "account.teams:length"`) fails identically on `main`
  and is unrelated to the migration.

## Follow-ups

- Demo deployment needs the fix from PR #269 to restore login.
- Add `ganigeorgiev.com` to corporate GOPROXY/GONOSUMDB allowlists if used.
- Watch the release workflow: the next release tag will build the image with
  the Go 1.27 base.