# repo-agent

Scans every GitHub repository this App is installed on, checks that Renovate is
actually doing its job, and emails a weekly digest. The scan runs Sunday at
18:00 UTC, so the digest is waiting on Monday morning.

Runs as a scheduled AWS Lambda function. This repository owns the function, its
schedule, state table and failure email; the account's foundations, including
the role its pipeline deploys with, are in
[jay-withers/aws-landingzone](https://github.com/jay-withers/aws-landingzone).
It moved from Azure in December 2026
([why AWS](docs/design.md#the-move-to-aws)).

Written in Go (`cmd/repoagent`, `internal/`), and shipped as a zip holding one
static binary. It was ported from Python with no visible
change; see [The Go port](docs/design.md#the-go-port).

## Why it exists

Renovate failing is silent. A preset that stops resolving, an automerge that
quietly stopped, a dependency dashboard full of config errors nobody opens — all
of them look identical to "no updates this week" from the outside.

The finding that prompted this: `jay-withers/template-renovate` was renamed to
`jay-withers/renovate`, but several repos still extended the old name. It kept
working only through GitHub's rename redirect, which would evaporate the moment
anything was created at the old path — breaking preset resolution everywhere at
once, on a dependency PR nobody reads closely.

## Status

**Working.** Four stages, and the order of the middle two is the design:

1. **Fetch** — the REST installation list, then GraphQL queries, three
   repositories at a time, for
   the Renovate config, README, Dockerfile, workflow files, open pull requests,
   branches and newest releases of each repository, then one REST page each of
   its issues, recent runs on the default branch, open code scanning, secret
   scanning and Dependabot alerts, and Actions secret names. A repository whose
   query fails is named in the digest as unread, not reported as missing files.
2. **Check** — pure functions turn each snapshot into findings. Everything
   the digest reports as fact is established here.
3. **Triage** — DeepSeek orders those findings and writes a short paragraph of
   context. It cannot add, remove or alter one.
4. **Report** — rendered and emailed.

Stage 3 is the only one that can be skipped. No `DEEPSEEK-API-KEY`, or a failed
call, and the digest goes out with its findings in severity order and no
commentary.

Under the findings, **Shipped this week** lists the releases each repository
published in the seven days before the run, prereleases and drafts left out.
The query reads each repository's newest ten releases, so a repository whose
ten are all from this week is marked "… and more". It is reported fact, like
the repository list: never sent to the model, never counted, never saved.

Every digest ends with what the commentary cost and what is left to pay for the
next one:

```
repo-agent v0.1.0
triage deepseek-flash · 2,702 in (0 cached) / 744 out · ~$0.0009 · $9.99 left
```

The cost carries a `~` because it is computed from a price table maintained by
hand and will go stale; the balance comes from DeepSeek's own endpoint and does
not. The balance is the one worth watching — a job that quietly stops triaging
on an empty account is exactly the kind of silent failure this agent exists to
catch elsewhere. Below $1 the digest opens with a line saying so, read even when the call
itself failed (an empty account answers 402); the subject stays as it is.

### What it checks

| Check | Severity | What it means |
|---|---|---|
| `renovate.missing_config` | high | No config at any path Renovate reads |
| `renovate.onboarding_unmerged` | high | Onboarding PR never merged, so Renovate opens nothing |
| `renovate.config_error` | high | Renovate's open "Action Required: Fix Renovate Configuration" issue: Renovate cannot parse its config and does nothing (needs the Issues permission) |
| `renovate.dashboard_problems` | high/medium | Dependency Dashboard lists "Repository problems" (high) or "Errored" updates (medium), named (needs the Issues permission) |
| `renovate.security_pr_open` | high | Renovate `[SECURITY]` PR open 2+ days, named |
| `delivery.deploy_failed` | high | Open `deploy-failed` issues: a deploy or apply on main failed and hasn't succeeded since (needs the Issues permission) |
| `delivery.build_failed` | high | Open `build-failed` issues: a scheduled build of main failed (doesn't build, or Trivy's gate), so every PR's `container-build` fails until it's fixed (needs the Issues permission) |
| `renovate.blocked_prs` | high | Renovate PRs BLOCKED (a required check failing) or DIRTY (conflicts) for 5+ days, named: auto-merge will never take them |
| `delivery.terraform_pending` | medium | Open `terraform-pending` issues: Terraform changes on main waiting for a manual `cd-terraform` run (needs the Issues permission) |
| `delivery.failing_on_main` | medium | A workflow's latest finished run on the default branch failed or timed out, named with how many days it has been red; cancelled, skipped and running runs are passed over, and workflows an open `deploy-failed` or `build-failed` issue already reports are left out (needs the Actions permission) |
| `delivery.deploy_pending` | medium | Open `deploy-pending` issues: a release held from deploying (merged by a person, or carrying a major update) until `cd-publish` is run with its tag (needs the Issues permission) |
| `renovate.stalled_prs` | medium/high | Updates not being merged, or a backlog nearing `prConcurrentLimit` |
| `renovate.never_opened_a_pr` | high | Onboarded but never activated: no update has ever landed |
| `renovate.default_config_only` | low | Generated config nobody ever added a policy to |
| `renovate.pending_approval` | low | Updates waiting for approval under "Pending Approval" on the Dependency Dashboard, named (needs the Issues permission) |
| `renovate.gone_quiet` | low | Configured and onboarded, but no Renovate PR merged in 28+ days; silent where the 20-PR merged page can't tell |
| `renovate.freeze_in_place` | low | On the shared preset (`jay-withers/renovate`): `terraform.json` still has disabled "Freeze" rules: names what they hold and quotes what their descriptions say lifts them |
| `hygiene.no_ci` | high/low | No workflows — high when Renovate is configured, since updates merge on faith |
| `hygiene.no_readme` | medium | No README at the root |
| `hygiene.no_license` | medium | Public repository with no detectable licence |
| `hygiene.no_description` | low | Unidentifiable in a list |
| `hygiene.stale` | low | No pushes in six months |
| `hygiene.abandoned_prs` | low | Human PR idle 30 days (drafts 90) |
| `hygiene.stale_branches` | low | Branch head older than 90 days, no open PR, not a bot's |
| `estate.unmanaged` | high | On GitHub but absent from the `github-repos` catalogue |
| `estate.unreportable_required_check` | high | Catalogue requires a status check no workflow in the repo reports |
| `estate.unenforced_check` | medium | A workflow gates every PR, but the catalogue does not require its context |
| `estate.incomplete_terraform_lock` | high | Providers locked for fewer platforms than run Terraform |
| `estate.not_shared_preset` | low | Renovate config does not extend the estate's shared preset |
| `security.open_code_scanning_alerts` | high/medium/low | Open code scanning alerts (CodeQL, and Trivy's image findings), graded by the worst; silent where code scanning has never run or the App lacks the permission |
| `security.open_secret_scanning_alerts` | high | Open secret scanning alerts, with their types. The secrets and where they are is never read; silent where secret scanning is off or the App lacks the permission |
| `security.open_dependabot_alerts` | high/medium/low | Open Dependabot alerts, graded by the worst, naming package and advisory; silent where they are off or the App lacks the permission |
| `security.old_secrets` | low/medium | Repository Actions secrets not updated in 12+ months, by name; medium when any is 24+ months. Silent where the App lacks the permission |
| `workflows.unpinned_actions` | high | Third-party action referenced by a mutable tag |
| `workflows.unpinned_first_party_actions` | low | GitHub-owned action on a tag |
| `workflows.outdated_shared_workflows` | low/medium | The oldest SHA pin to `jay-withers/workflows` (by its `# vX.Y.Z` comment) is a minor or more behind that repo's highest stable release out before Monday; medium when a major behind. Patch lag is silent |
| `workflows.retired_runners` | medium | Runner image GitHub has withdrawn or will |
| `workflows.unscoped_token` | medium | No `permissions:` at the top or on every job, so the token takes the repo default |
| `workflows.pull_request_target_checkout` | high | `pull_request_target` workflow handling the PR's own head |
| `container.unpinned_base_image` | medium | Root Dockerfile `FROM` without a digest |
| `container.runs_as_root` | medium | Final stage has no non-root `USER` |
| `standard.drift` | low | Breaks a rule of factory's repo standard (Makefile targets, pre-commit hooks and pins, Renovate preset, commitlint, workflow timeouts and state-lock concurrency, Terraform modules not pinned to a commit), each named; a port of part of factory's `standard-check`, which stays the source of truth |

Archived repositories are skipped wholesale: every finding would be true,
unactionable and permanent, which is how you train someone to ignore an email.

**A repository carrying any topic in `ignore_topics` (default `no-scan`,
`tutorial`) is skipped entirely** — not fetched, not checked, not sent to the
model. Topics are applied by `github-repos` from its catalogue, so the exemption
is declared alongside the rest of a repository's configuration rather than
hidden in this agent's own state. Exempt repositories are named in the digest,
so an exemption added by mistake does not silently persist.

The estate checks are the ones worth having here specifically. This estate is
*declared* — `jay-withers/github-repos` holds a catalogue of every repository
and applies branch protection and required checks from it — so asking "does this
repo have branch protection" mostly re-reports that repo's own Terraform. The
useful inversion is coverage: **what exists on GitHub that the catalogue does
not know about**, since nothing is enforcing anything on it.

## Design

**Deterministic first.** Every check is a pure function of a `RepoSnapshot` —
no I/O, no clock — so they are tested by constructing one directly with no HTTP
anywhere near the test. A model is only worth involving for triage across the
whole fleet ("which three of these thirty matter this week"), and even then
every *figure* in the email is computed. The model gets to write commentary and
an ordering, and is told the tables are already above its text.

Three things enforce that structurally rather than trusting the prompt: the
reply is validated against a schema, invented finding ids are dropped, and any
finding the model omits is appended in its original order. The set that goes in
is the set that comes out.

**Suggestions are the one place the model speaks for itself**, and they are kept
apart at every level — their own field, their own section, excluded from every
total and from the subject line, and never written to the state document. A
suggestion can never become something the scanner remembers having checked.
Coded checks only cover what someone thought to write; this covers the rest,
labelled as opinion.

That rule is not paranoia. market-agent's summary job, given a reconciliation
count and no trades table, accurately reported from what it had been given that
nothing had happened on a day three trades executed. The defence is not a better
prompt — it is never letting the model near a number that gets reported.

**Weekly, with a memory.** One JSON document in a DynamoDB item, read at the
start of a run and written at the end, lets the digest say what is **new** since last week
and what has been **resolved**. One item, not a schema: the whole access pattern
is read-whole then write-whole, once a week, with no concurrent writer.

Losing it costs one week's deltas and every suppression, so the table has
deletion protection. A scan that can't read the document fails before sending
anything, rather than reporting everything as new and overwriting it.

`Finding.id` is a stable hash of `repo:check`, so two scans of an unchanged
repository agree about what they are looking at. Everything else depends on that.

**Findings you have decided to live with can be suppressed**, with a reason and
optionally an expiry:

```bash
make state                      # what it remembers, including suppressions
export STATE_TABLE=repoagent-dev-state AWS_REGION=eu-west-2
go run ./cmd/repoagent suppress a1b2c3d4e5f6 \
  --reason "deliberate teaching repo" --until 2026-12-01
go run ./cmd/repoagent unsuppress a1b2c3d4e5f6
```

The reason is required, not optional — in six months an unexplained suppression
is indistinguishable from a bug. Suppressed findings never reach the model, and
the digest reports how many are held back so they do not become invisible.

**LLM triage is optional and off by default.** `DEEPSEEK-API-KEY` is read with
`settings.OptionalSecret`, so its absence switches the step off instead of failing the
run. Worth knowing what setting it switches on: repository names, the findings,
and truncated Renovate config, README and Dockerfile text are sent to DeepSeek,
which is China-hosted and whose terms permit training on inputs. Only
repositories that actually have a finding are described in the prompt, and each
file is clipped hard before it goes — a cost control and a privacy one. For
secret scanning, Dependabot and secret age findings only counts and severities
are sent: no secret types, secret names, packages or advisory ids. A repository
with an open secret scanning alert sends no file contents or finding details,
since the secret may be in them.

**No search API, ever.** GitHub's search endpoints have a far tighter secondary
rate limit than the core API, and they signal it with **403, not 429**. Four
search calls per repository across eleven repositories tripped it within seconds
during design. Everything needed is available from the core REST API and from
GraphQL. `internal/fetch` retries 403 for the same reason.

**The digest is pinned by golden files.** `testdata/golden/*/fixture.json`
describe what GitHub, DeepSeek and the state store answer, and between them
they fire every check. The suite replays each fixture through the scan and
compares the digest's subject, text and HTML, the DeepSeek prompt, the
GraphQL query and the saved state document with `testdata/golden`, byte for
byte. Those files were written by the Python implementation before it was
retired, so they are what "the port changed nothing" was measured against. A
change to the digest changes them in the same PR, deliberately.

## Local development

`internal/settings` reads every secret from the environment first, then
`.env`, and only then from Parameter Store, which is what makes this work with no
AWS at all:

```bash
make install
cp .env.example .env    # fill in GITHUB_APP_ID and GITHUB_APP_PRIVATE_KEY
make run                # scans real GitHub, prints the digest, sends nothing
```

`make run` is `repoagent render`. `repoagent scan` is the same path plus the
email, and it needs `RESEND_API_KEY` and `DIGEST_EMAIL_TO`.

```bash
make test      # gofmt, golangci-lint, go test -race; no network, no AWS, no credentials
make typecheck # go vet
make lint      # every pre-commit hook
```

Against the deployed function (`aws login --region eu-west-2`):

```bash
make start         # trigger one scan now
make logs          # the last day's logs, followed
make state         # what the scan remembers between runs, suppressions included
make deployed-tag  # the release live on the function
make secrets       # prompt for each secret and save it to Parameter Store
```

Terraform: `make validate` (no credentials), `make fmt`, `make plan`, and
`make apply` for the first apply only (see [First-time setup](#first-time-setup)).
`make` with no target lists everything.

The reasoning behind the design, and each check's history, are in
[docs/design.md](docs/design.md) and [docs/checks.md](docs/checks.md).

## The GitHub App

A GitHub App rather than a personal access token: a PAT expires within a year,
belongs to one person and carries that person's whole account, whereas an
installation token is scoped to the repositories the App is installed on and
needs no diary entry to rotate.

Create it under your account with these **read-only** permissions — Metadata,
Contents, Issues, Pull requests, Checks, Actions, Administration, Code scanning
alerts, Secret scanning alerts, Dependabot alerts, Secrets — and install it on
**all repositories**, so a new repo is covered without a config change. Code
scanning alerts, Issues, Actions, Secret scanning alerts, Dependabot alerts and
Secrets are optional: without them the code scanning, delivery, failing-on-main,
secret scanning, Dependabot and secret age checks are silent and nothing else
changes.

Then record the App ID and download the private key. The installation ID is
**not** configured: it is looked up from the App's own credentials, which is one
fewer secret to rotate or get wrong.

## Secrets

Terraform creates **no secret values**: nothing secret belongs in source or in
state. `make secrets` prompts for each one and saves it to Parameter Store as a
`SecureString` under `/repoagent-dev/`, without putting it on a command line:

| Secret | Notes |
|---|---|
| `GITHUB-APP-ID` | From the App's settings page |
| `GITHUB-APP-PRIVATE-KEY` | The PEM file. `make secrets` asks for its path |
| `RESEND-API-KEY` | |
| `DIGEST-EMAIL-TO` | Absent means build the digest and send nothing, so email is opt-in. Must be plain ASCII |
| `DEEPSEEK-API-KEY` | Optional. Absent switches triage off and the digest goes out without commentary (see [Design](#design)) |

The ASCII rule is not hypothetical: market-agent lost a day's summary to a
recipient stored with curly quotes pasted from something that autocorrects.
`internal/mailer` refuses it before the request, with a message that names the
problem.

None of these are needed for `terraform apply`. They are read on every run, so
changing one needs no redeploy.

## Deploying

A merge that changes the app publishes a release with `repoagent.zip` attached.
It then deploys itself, unless it carries a major dependency update, or
Terraform is waiting to be applied or failed. Those open a `deploy-pending`
issue, and go live when `cd-publish` is run from the Actions tab with the tag.
Run it the same way to redeploy or roll back: the zip already on a release is
never rebuilt. Releases from before the move to AWS have none.

**Every deploy is checked, and a failed one rolls back.** The shared
`container-apps-deploy.yml` (`cloud: aws`) records `make deployed-tag`, runs
`make deploy`, then `make smoke`, which checks the release is live and invokes
the function with `{"command":"selfcheck"}`. That checks the settings, secrets,
GitHub App and state table a real run needs, and sends nothing. If either step
fails, the recorded release is redeployed and the run fails, so a
`deploy-failed` issue says which version is live.

`make deploy` with no tag is a hard error.

**A failed scan emails you**, through SNS, and is not retried: a retry after the
digest went out would send it twice. Fix the cause, then `make start`.

## First-time setup

1. [aws-landingzone](https://github.com/jay-withers/aws-landingzone) must be
   applied: it creates the state bucket, the role this pipeline uses and the
   permissions boundary on the roles created here. github-repos puts that role
   on the `dev` environment.
2. Create [the GitHub App](#the-github-app) and **install it**: creating it and
   installing it are separate steps, and the second is easy to miss.
3. Run `cd-terraform` by hand. Then click the link in AWS's "Subscription
   Confirmation" email, or failures go nowhere.
4. `make secrets`.
5. To keep an earlier state document, `make restore STATE_FILE=state.json`. It
   refuses if the table already holds one.
6. Run `cd-publish` with the newest release. Until then the function is a
   placeholder that fails.
7. `make start`, then check the digest arrived.

## CI

Thin callers of reusable workflows in
[jay-withers/workflows](https://github.com/jay-withers/workflows), pinned by
commit SHA with the tag as a comment. Because they are reusable-workflow calls,
the status check contexts are namespaced `<caller job id> / <reusable job name>`
— read them off `gh pr checks` rather than inferring them.

Required checks (set in github-repos): `pre-commit / Pre-commit`,
`test / Test`, `terraform / Terraform` and `terraform-plan`.

- **ci-pre-commit**: every hook.
- **ci-go** (`test / Test`): workflows' `go.yml`: gofmt, vet,
  golangci-lint, `go mod tidy -diff`, the race-enabled suite with the golden
  tests, and two coverage floors (the module's total, and the lines a PR
  changes, each at least 90%).
- **ci-codeql**: CodeQL code scanning of the Go and of the workflows.
- **cd-tag** → **cd-publish**: a release on every merge; when app files
  changed, the zip is published (see [Deploying](#deploying)).
- **ci-terraform**: validates, and plans `dev` as a PR comment.
- **cd-terraform**: applies `dev` on a merge that touches Terraform, before the
  release deploys. A plan that deletes or replaces anything opens a
  `terraform-pending` issue instead and waits for a run by hand (Actions → Run
  workflow).
- **schedule-drift**: a nightly plan of dev, which warns on its own run page.
  **manual-terraform-unlock** releases a stuck state lock.

Generated input/output reference: [`terraform/README.md`](terraform/README.md).
