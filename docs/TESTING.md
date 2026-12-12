# Testing

Last verified against the repository: 2026-09-13.

## Backend suites

Run the default (unit) suite with the two database variables unset:

```bash
cd backend
env -u TEST_DATABASE_URL -u TEST_REDIS_URL go test ./... -count=1
```

Unsetting `TEST_DATABASE_URL` and `TEST_REDIS_URL` is the safest ordinary unit
workflow. The helpers skip database tests when the URL is unset
(`backend/internal/testutil/db.go:14-22`), but a few older repository
integration files are still untagged and use whatever database is exported, so
a shell that exports the variables makes the unit run touch shared state. Keep
the variables set only when pointing at disposable PostgreSQL and Redis for the
integration run below. Every database-backed test file in `backend/internal/services`
begins with `//go:build integration` (line 1 of each `*_integration_test.go`
there), so the default run does not select them even when the variables are
exported.

CI builds and vets all packages (`.github/workflows/ci.yml:58-62`) and runs the
tagged race suite below (`.github/workflows/ci.yml:117-128`); it does not run
the default unit command.

Database/Redis integration files begin with `//go:build integration`, for example
the credential-leak regression
(`backend/internal/handlers/session_credential_leak_integration_test.go:1-3`). Run
the tagged suite against disposable PostgreSQL 17 and Redis 7:

```bash
cd backend
TEST_DATABASE_URL='postgres://...' TEST_REDIS_URL='redis://...' \
  go test -count=1 -p 1 -race -tags integration ./...
```

`-p 1` is required, not a speed preference. All package test binaries share the
same database and Redis, and fixture cleanup issues `TRUNCATE ... CASCADE`; package
parallelism makes them truncate each other's state and can deadlock
(`.github/workflows/ci.yml:118-123`,
`backend/internal/testutil/db.go:39-49`). The CI integration job provides one
PostgreSQL and one Redis service and uses `-p 1`
(`.github/workflows/ci.yml:76-128`).

The migration job is narrower than an upgrade rehearsal: it runs up, down-all,
and up against a fresh empty database (`.github/workflows/ci.yml:222-257`). It
cannot reveal data-dependent replay failures such as migration 22 meeting a
populated immutable audit log; that tested recovery is in
[RECOVERY.md](RECOVERY.md).

The backup/restore regression harness is separate:

```bash
cd backend
scripts/tests/backup-restore-test.sh
```

It uses isolated source and target PostgreSQL containers and tests the four
Track F fixes (`backend/scripts/tests/backup-restore-test.sh:1-18,65-87`). It exits
zero with `SKIP` when Docker or Go is missing, so inspect its summary rather than
using the exit code alone (`backend/scripts/tests/backup-restore-test.sh:51-52,310-311`).

## Frontend and contract checks

The frontend CI job runs `npm ci`, ESLint, `tsc --noEmit`, and the production
build (`.github/workflows/ci.yml:259-287`); marketing runs `npm ci`, `npm run check`,
and its build (`.github/workflows/ci.yml:289-306`). CI also checks sqlc generation
drift (`.github/workflows/ci.yml:166-193`), generated frontend API type drift
(`.github/workflows/ci.yml:195-220`), and lints `openapi.yaml`
(`.github/workflows/ci.yml:308-319`). OpenAPI lint proves syntax/ruleset
compliance, not router/spec parity; the separate parity job runs
`TestRouterOpenAPIParity` (`.github/workflows/ci.yml:130-146`).

## Playwright topology

The e2e package runs `playwright test` and offers desktop, mobile, and headed
variants (`e2e/package.json:5-11`). Playwright is fully parallel with two workers,
retains failure screenshots/video/traces, and collects each declaration for
desktop, mobile, and tablet (`e2e/playwright.config.ts:6-22,25-47`). Start the
isolated two-backend/two-frontend stack before executing it; the stack endpoints
are fixed at 8090/8095 and 3000/3001
(`scripts/manual-testing-up.sh:1-10,62-80,105-123`).

CI executes only the `desktop` project and requires 75 passed and 59 skipped
(`.github/workflows/ci.yml:446-454`). It does not run the mobile or tablet
projects, so a green CI workflow is not a mobile or tablet e2e pass.

## Adding the mobile and tablet projects to CI

All three projects pass at **75 passed / 59 skipped / 0 failed / 0 flaky** —
the same counts, because every declaration is collected once per project. What
the e2e job needs, beyond what it already does for desktop:

1. **Install WebKit.** The job installs Chromium only. Change it to
   `npx --prefix e2e playwright install --with-deps webkit chromium`. WebKit
   needs `libavif16`, `libgav1-1` and `libyuv0` on top of Chromium's
   dependencies; `--with-deps` installs them and needs root, which the GitHub
   runner has. Without `libavif16` the browser will not launch at all — that
   symptom is what the projects were misdiagnosed as for months, and it is not
   what was actually wrong with them.
2. **Keep the frontend off `upgrade-insecure-requests`.** The job builds in
   production mode and serves over plain `http://localhost:3000`, so the CSP
   directive must stay suppressed or WebKit rewrites the app's own chunks and
   the guest WebSocket to `https`/`wss` and every browser-driven case fails.
   The existing `ALLOW_LOCALHOST_BUILD: "true"` and
   `NEXT_PUBLIC_API_BASE: http://localhost:8090` already satisfy the gate
   (`frontend/next.config.ts:46-82`). If either is ever changed, assert it
   directly: `curl -sSD - -o /dev/null http://localhost:3000/staff/login |
   grep -i content-security-policy` must **not** contain
   `upgrade-insecure-requests`.
3. **Run and assert each project as its own step**, since the JSON report
   carries one set of stats per invocation:

   ```sh
   PLAYWRIGHT_JSON_OUTPUT_NAME=artifacts/mobile-results.json \
     npx --no-install playwright test --project=mobile --reporter=list,json
   node scripts/ci/assert-playwright-results.mjs e2e/artifacts/mobile-results.json 75 59
   ```

   Repeat verbatim for `tablet`. Match the desktop steps' working directories:
   the `playwright test` step runs with `working-directory: e2e`, the assertion
   runs from the repository root. The assertion script already fails on any
   non-zero failed or flaky count (`scripts/ci/assert-playwright-results.mjs:22-33`).

Budget roughly 40s per project on a warm stack, before the `retries: 2` the
config applies under CI (`e2e/playwright.config.ts:10`). Run the projects against
the production build the job already produces, not `next dev`: under `next dev`
on-demand recompilation delays the App Router's second navigation by one to two
seconds, which races `page.goto` and makes `G-01` and the screenshot sweep flaky
on WebKit. That race is a dev-server artefact — Chromium performs the identical
double navigation, roughly eighty milliseconds apart in a production build.

## Vacuity census and quarantine

The audit found tests that could remain green when the behavior in their titles
was broken. The accepted signatures are: swallowed failure, conditional/no-
assertion paths, success/failure widening, nonexistent response fields, claims
without an attempt, unreachable fixture state, UI claims tested only by `fetch`,
and assertions that merely repeat seeded values
(`release-certification/prompts/step0-a-e2e-quarantine.md:49-81`).

Exactly 59 declarations are deliberately written as `test.fixme`, each preceded
by a greppable `VACUOUS(sig-N)` explanation. The audited breakdown is 52
`QUARANTINE` plus 7 `UNREACHABLE`
(`audit/e2e-vacuity-census.md:12-18,29-41,61-73`). `test.fixme` here means a known
broken test that must be repaired; the task explicitly rejected `test.skip`
because “not applicable” would hide the debt
(`release-certification/prompts/step0-a-e2e-quarantine.md:28-47,99-105`). Do not
turn one back into `test(...)` by merely widening its accepted outcome.

Reproduce the current declaration counts instead of copying an old total:

```bash
find e2e -type f -name '*.spec.ts' | wc -l
rg --glob '*.spec.ts' -c '^\s*test\s*\(' e2e | awk -F: '{s+=$2} END{print s+0}'
rg --glob '*.spec.ts' -c '^\s*test\.fixme\s*\(' e2e | awk -F: '{s+=$2} END{print s+0}'
(cd e2e && npx --no-install playwright test --list) | tail -n 1
```

At the 2026-09-12 census checkpoint the results were 109 spec files, 74 raw
`test` declarations, 59 `test.fixme`, and 399 project cases
(`audit/e2e-vacuity-census.md:20-57`). The current tree adds the executing F-07
staff-cancel UI declaration (`e2e/frontend/F-07-staff-cancels-payment-through-ui.spec.ts:15-99`),
so the reproducible current result is 110 files, 75 raw declarations, 59 fixmes,
and 402 cases across three projects. Of the 75 raw declarations, five screenshot
sweeps are `ARTIFACT`: they execute to produce images but are not correctness
coverage (`audit/e2e-vacuity-census.md:3-18`). That leaves 70 currently classified
trusted executing declarations, multiplied to 210 project cases; this is an
arithmetic update to the census, not a fresh adversarial review of F-07.

Six quarantined settlement declarations also sit under `test.describe.skip`
because those settlement scenarios are outside the current manual-confirmation
flow (`audit/e2e-vacuity-census.md:90-107`). Seven webhook signature/timestamp
checks are enabled because the public webhook route and its signature boundary
exist regardless of settlement integration
(`audit/e2e-vacuity-census.md:90-113`,
`backend/internal/server/server.go:242-254`).

## Historical identifier trap

The removed `docs-before-rebuild:docs/history/operational-correctness-audit.md` used a colliding
F-number scheme; for example, its F-27 was a theme-management item, not the newer
credential-leak finding. Always cite the ledger beside an F-number
(`audit/findings-ledger.md:9-13`). The removed audit remains retrievable only from
the `docs-before-rebuild` tag, so agents do not encounter it as current guidance.
