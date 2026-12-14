# repo-agent

Scans every GitHub repository this App is installed on, checks that Renovate is
actually doing its job, and emails a weekly digest. The scan runs Sunday at
18:00 UTC, so the digest is waiting on Monday morning.

Runs as a scheduled Container Apps job on the shared environment in
[jay-withers/azure-container-apps](https://github.com/jay-withers/azure-container-apps).
This repository owns its own resource group, Key Vault, identity and the job
itself; the environment it runs on is shared and resolved by name.

Written in Go (`cmd/repoagent`, `internal/`), and shipped as a single static
binary on a distroless image. It was ported from Python with no visible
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

**Weekly, with a memory.** One JSON document in a blob — read at the start of a
run, written at the end — lets the digest say what is **new** since last week
and what has been **resolved**. A blob, not a database: the whole access pattern
is read-whole then write-whole, once a week, with no concurrent writer.

Losing it costs one week's deltas, not correctness, which is why it is LRS with
no `prevent_destroy`. Blob versioning is on, so every prior week's document is
still retrievable.

`Finding.id` is a stable hash of `repo:check`, so two scans of an unchanged
repository agree about what they are looking at. Everything else depends on that.

**Findings you have decided to live with can be suppressed**, with a reason and
optionally an expiry:

```bash
make state                      # what it remembers, including suppressions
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
describe what GitHub, DeepSeek and the state blob answer, and between them
they fire every check. The suite replays each fixture through the scan and
compares the digest's subject, text and HTML, the DeepSeek prompt, the
GraphQL query and the saved state document with `testdata/golden`, byte for
byte. Those files were written by the Python implementation before it was
retired, so they are what "the port changed nothing" was measured against. A
change to the digest changes them in the same PR, deliberately.

## Local development

`internal/settings` reads every secret from the environment first, then
`.env`, and only then from Key Vault, which is what makes this work with no
Azure at all:

```bash
make install
cp .env.example .env    # fill in GITHUB_APP_ID and GITHUB_APP_PRIVATE_KEY
make run                # scans real GitHub, prints the digest, sends nothing
```

`make run` is `repoagent render`. `repoagent scan` is the same path plus the
email, and it needs `RESEND_API_KEY` and `DIGEST_EMAIL_TO`.

```bash
make test      # gofmt, golangci-lint, go test -race; no network, no Azure, no credentials
make typecheck # go vet
make lint      # every pre-commit hook
```

Against the deployed job (`az login`):

```bash
make start         # trigger one scan now
make logs          # the latest execution's logs
make state         # what the scan remembers between runs, suppressions included
make deployed-tag  # the image tag live on the job
make secrets       # print the az commands that set the Key Vault secrets
```

Terraform: `make validate` (no credentials), `make fmt`, `make plan`, and
`make apply` for the first apply only (see [First-time setup](#first-time-setup)).
`make` with no target lists everything.

The reasoning behind the design, and each check's history, are in
[docs/design.md](docs/design.md) and [docs/checks.md](docs/checks.md).

### A locally emulated image

`make build` cross-builds `linux/amd64` because that is all Container Apps
runs, and on an arm64 host that image runs under QEMU. The Python image's
logging vanished under QEMU (exit 1, zero bytes of output), so an emulated run
told you nothing. The Go binary is static and logs to stdout, but the habit is
still worth keeping: to see what really happens, build natively (`docker
buildx build --load -t repoagent:native .`) or `make run` outside Docker. CI
runners and Container Apps are both native amd64.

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

Terraform creates the Key Vault but **no secret values** — nothing secret
belongs in source or in state. `make secrets` prints the exact commands:

| Secret | Notes |
|---|---|
| `GITHUB-APP-ID` | From the App's settings page |
| `GITHUB-APP-PRIVATE-KEY` | The PEM. Use `--file`, not `--value` — its newlines matter, and a shell-quoted value mangles them into a key that fails to parse |
| `RESEND-API-KEY` | |
| `DIGEST-EMAIL-TO` | Absent means build the digest and send nothing, so email is opt-in. Must be plain ASCII |
| `DEEPSEEK-API-KEY` | Optional. Absent switches triage off and the digest goes out without commentary (see [Design](#design)) |

That last one is not hypothetical: market-agent lost a day's summary to a
recipient stored with curly quotes pasted from something that autocorrects,
invisible in `az keyvault secret show` output. `internal/mailer` now refuses it before
the request, with a message that names the problem.

None of these are needed for `terraform apply` — they are read at runtime, which
is deliberate. A Container Apps revision carrying a native Key Vault *reference*
hard-fails when the secret is absent; resolving at runtime means the apply and
the secrets are independent, and changing the recipient is one `az` call and the
next run, with no redeploy.

## Deploying

**Releases deploy themselves.** When a merge publishes a new image,
`cd-publish`'s `deploy` job runs this same `make deploy IMAGE_TAG=<release>`
against dev, through the shared `container-apps-deploy.yml` (OIDC in the `dev`
GitHub environment). To redeploy an existing tag — after a failed deploy, or an
apply that recreated a workload — run `cd-publish` from the Actions tab with
that tag. Running `make deploy` by hand is for anything else, such as a
rollback.

**Every deploy is checked, and a failed one rolls back.** Before deploying,
the workflow records `make deployed-tag` (the tag on the job now). After it,
`make smoke` (jay-withers/workflows' `scripts/smoke.sh`, fetched at the commit
cd-publish pins) checks that the scan job is configured with the new
tag, then starts one run of each with its args swapped for `repoagent selfcheck`,
which checks the settings, secrets and storage a real run needs and does
nothing else, and waits for it to succeed. If the deploy or the check fails, the workflow redeploys the recorded tag and fails the run, so a
`deploy-failed` issue says whether the job is back on the old version.

```bash
make build IMAGE_TAG=v0.0.1
make push  IMAGE_TAG=v0.0.1
make deploy IMAGE_TAG=v0.0.1
make start                     # a scheduled job has no other way to be triggered
```

`make deploy` with no tag is a hard error. `build` and `push` default to the
local git SHA because that is what you want when iterating; deploying that
default would silently roll the job onto whatever commit happens to be checked
out, which may never have been pushed.

The job's image and env are under `lifecycle { ignore_changes }`, so `make
deploy` (az cli) owns them after the first revision and `terraform plan` will
report no change even when the running image has moved on. The corollary: a
change to any *other* value in `common_env` also needs a `make deploy` to land.

### The one rule about `command`

**Terraform sets no `command` on the job — only `args`.** The image's
`ENTRYPOINT` is the single source of truth for the executable's name.

market-agent took a full outage from the alternative: its `command =
["marketagent"]` sat under `ignore_changes`, went stale when the console script
was renamed, and every workload crash-looped on `exec: "investagent": executable
file not found`. The Terraform there had already been corrected; the ignore meant
the apply never pushed it, and the az-cli deploy path does not touch `command`.

## First-time setup

The platform must exist first, and the image must exist before the job that
pulls it:

1. Apply `azure-container-apps` (dev).
2. Create the GitHub App **and install it** — two separate actions, and the
   second is easy to miss. Give it the read-only permissions listed under
   [The GitHub App](#the-github-app), on **All repositories** so a new repo is
   covered with no config change. Changing permissions on an existing installation raises a
   request that has to be accepted before it takes effect.
3. Merge to `main` here — `cd-tag` mints a version, `cd-publish` pushes the image.
4. **Check the GHCR package is public** — the job has no pull secret, so a
   private package fails the pull. On the first release here it was already
   public and linked to the repository, which the
   `org.opencontainers.image.source` label in the Dockerfile is what earns.
   Worth confirming rather than assuming:
   `gh api user/packages/container/repo-agent%2Frepoagent --jq .visibility`
5. `make apply ENV=dev`. After this first apply, Terraform changes go through
   `cd-terraform`: it plans on merge and applies when you run it by hand.
6. `make secrets`, and run what it prints.
7. `make start`, then check the digest arrived.

Ordering, not placeholders: a placeholder image seeds a revision you then have
to remember to replace.

## CI

Thin callers of reusable workflows in
[jay-withers/workflows](https://github.com/jay-withers/workflows), pinned by
commit SHA with the tag as a comment. Because they are reusable-workflow calls,
the status check contexts are namespaced `<caller job id> / <reusable job name>`
— read them off `gh pr checks` rather than inferring them.

Required checks (set in github-repos): `pre-commit / Pre-commit`,
`test / Test`, `terraform / Terraform`, `terraform-plan` and
`container-build`.

- **ci-pre-commit**: every hook.
- **ci-go** (`test / Test`): workflows' `go.yml`: gofmt, vet,
  golangci-lint, `go mod tidy -diff`, the race-enabled suite with the golden
  tests, and two coverage floors (the module's total, and the lines a PR
  changes, each at least 90%).
- **ci-codeql**: CodeQL code scanning of the Go and of the workflows.
- **cd-tag** → **cd-publish**: a release on every merge; when app files
  changed, the image is published and deployed (see [Deploying](#deploying)).
- **schedule-drift**: a nightly plan of dev, recorded in the platform's
  `OpsEvents_CL` table. **manual-terraform-unlock** releases a stuck state
  lock.

`ci-container-build`'s **`container-build`** gate is a required check. The
workflow runs on every pull request; a `changes` job decides whether the image
build runs, and the gate passes when it was skipped and fails when it failed. It
used to be path-filtered on the trigger and so could not be required, which let
Renovate auto-merge a base image that could not build (Python 3.15, when the
image was still Python).

`ci-terraform` plans `dev` only, unlike the other Terraform repos. This
configuration resolves the shared environment with a data source, so a plan
against an environment the platform was never applied to fails at plan time.
The plan runs in the `dev` GitHub environment, which holds the Azure login
variables, and is posted as a PR comment.

`cd-terraform` plans dev on every merge that touches Terraform, with the same
shared workflow, and applies only when run by hand (Actions → Run workflow); a
merge whose plan has changes opens a `terraform-pending` issue until then. Role assignments inside the
resource group apply there too: github-repos owns the group and grants the
pipeline conditioned RBAC Administrator on it.

Generated input/output reference: [`terraform/README.md`](terraform/README.md).
