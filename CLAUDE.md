# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this repo does

One Go binary (`cmd/repoagent`, packages in `internal/`), one AWS
Lambda function on a weekly schedule. It reads
every GitHub repository the App is installed on, checks Renovate is actually
working, and emails a weekly digest that is waiting on Monday morning.

`README.md` covers *why* and how to run it. This file is the rules, one line
each. The reasoning behind them, and the incidents that made them, are in
[docs/design.md](docs/design.md) and [docs/checks.md](docs/checks.md): read the
linked section before changing the thing a rule protects.

It was Python until November 2026, and was ported with no visible change
([Go port](docs/design.md#the-go-port)).

**Status: working.** It authenticates, lists every repository, fetches detail
for them with batched GraphQL queries, runs deterministic checks, asks
a model on Bedrock to triage the results, and emails a digest.

## Commands

```bash
make install   # mise tools (Go, golangci-lint, Terraform tools) + pre-commit hooks
make test      # gofmt, golangci-lint, go test -race: no network, no AWS, no credentials
make typecheck # go vet
make lint      # every pre-commit hook
make run       # repoagent render: scans real GitHub, prints the digest, sends nothing
make validate  # terraform init -backend=false + validate
make deploy IMAGE_TAG=vX.Y.Z
make state     # print what the scan remembers between runs
make url       # says there's none: it's a scheduled function
```

`make` with no target lists the rest.

## Rules

### State and suppressions ([history](docs/design.md#history))

- **`Finding.id` is load-bearing**: a hash of `repo:check`. Change how it's
  computed and every finding in the estate reads as new for a week.
- **State is saved last, after the email, and only if it was sent.** `render`
  never saves.
- `repoagent suppress` requires `--reason`. An unparseable expiry *expires*.
- **A state read that fails stops `scan` before the email, and every write**;
  only a missing document means "everything is new". A refused email or a failed
  save fails the run.

### Output ([Go port](docs/design.md#the-go-port))

- **`testdata/golden` pins every visible output**: digest subject, text and
  HTML, the model's prompt, the GraphQL query, the state document. The Python
  wrote them; nothing regenerates them now. A change to one of those outputs
  edits its golden file in the same PR, deliberately, and the PR says so.
- Output formatting goes through `internal/pyfmt` (`repr` for quoted titles,
  `{:,}`, `splitlines`, `html.escape`, `json.dumps`), never Go's look-alikes:
  they differ in corners the golden files catch.
- Logs keep the Python line format and logger names (`internal/logging`), not
  JSON: obsview groups errors by masking quoted values.

### Infrastructure ([AWS](docs/design.md#the-move-to-aws), [two-repo split](docs/design.md#the-two-repo-split), [deploy](docs/design.md#make-deploy-is-aws-cli-not-terraform-apply))

- Only `dev` exists. Every resource is named `repoagent-<env>*`: the Makefile
  and aws-landingzone's deploy role both rely on it.
- **Every role here carries `permissions_boundary`.** A new AWS service or
  runtime action needs aws-landingzone's deploy role or boundary changed first.
- **Lambda's retries stay at 0**: a retry could send the digest twice.
- **An event with no command runs `selfcheck`**, never `scan`.
- `make deploy` is aws cli, not an apply: the code is under `ignore_changes`,
  everything else about the function is Terraform's. A release's zip is never
  rebuilt.
- The AWS provider is pinned exactly while the HashiCorp freeze lasts.

### Secrets ([secrets](docs/design.md#secrets))

- Terraform creates **no** `aws_ssm_parameter`. `make secrets` prompts for the
  values; never put one on a command line.
- `settings.Secret()` reads the environment, then `.env`, then Parameter Store,
  and a secret the store lacks is an error. Never commit a filled-in `.env`.
- `DIGEST-EMAIL-TO` is optional, and must be plain ASCII.

### Checks ([checks](docs/checks.md))

- **Checks are pure `func(model.RepoSnapshot) []model.Finding`** with no I/O
  (`internal/checks`), tested by building a snapshot.
- **A tri-state's nil stays silent**: `InCatalogue`, `CodeScanningAlerts`,
  `SecretAlerts`, `DependabotAlerts`, `ActionsSecrets`, `OpenIssues`,
  `Branches`, `RenovatePREver`, `MergedPRs`, `RequiredChecks`, `RunsOnMain`,
  `SharedWorkflows` (pointers). In `RequiredChecks`, a pointer to an empty slice is a claim, not an unknown.
- **A repository the detail query did not answer for is `DetailUnread`**, not
  empty: only `checks.withoutDetail` runs on it and its findings stay in state,
  as do findings compared against it (`scan.unknowable`).
- Repos with a topic in `ignore_topics` (`no-scan,tutorial`) are skipped but
  named in the digest.
- The `deploy-failed` / `build-failed` / `terraform-pending` / `deploy-pending` **label names
  are a contract** with jay-withers/workflows
  ([delivery](docs/checks.md#delivery-what-the-shared-workflows-are-waiting-on)).
- Lock files, workflows and `standard.drift`'s files are read whole
  (`blobText(..., false)`). Only prompt-bound files are capped.
- **`standard.drift` ports part of factory's `scripts/standard-check.py`**, <!-- docs-check: ignore -->
  which stays the source of truth: change a ported rule, its wording or the
  skip/exception tables in both
  ([drift](docs/checks.md#drift-from-the-repo-standard)).
- **The scan runs Sunday 18:00 UTC, and `BacklogMinAgeDays` and
  `BlockedPRDays` are coupled to it.** Move one and the other moves with it
  ([schedule](docs/checks.md#the-scan-runs-on-sunday-and-that-is-load-bearing)).

### The model ([what it may do](docs/design.md#the-checks-and-what-the-model-is-allowed-to-do))

- `internal/llm` contributes `summary`, `themes` and `suggestions` only. **The set of
  findings that goes in is the set that comes out.**
- Suggestions are never totalled, never in the subject line, and **never
  written to state**.
- Never send file paths of an alert, or workflow contents, to the model.
  A finding whose detail names files sets `PromptDetail`, which the prompt sends
  instead (`standard.drift`).
- **The model is a gpt-oss one on Bedrock in London**, named once in
  `terraform/locals.tf`. aws-landingzone's boundary allows no other, and
  `internal/llm` needs its price
  ([model](docs/design.md#gpt-oss-on-bedrock)).
- **Secret types, secret names, Dependabot packages and advisory ids never go to
  the model or into a title**: they are `Detail` only
  ([alerts](docs/checks.md#security-alerts-and-secret-age)). A secret scanning
  alert is parsed as type and date alone, requested with `hide_secret=true`.
  A repository with one open sends no file contents or finding details.

### GitHub API ([GitHub API](docs/design.md#github-api))

- **No search API, ever.** Its secondary limit answers 403, which
  `internal/fetch` retries.
- The detail query batches three repos (more times out), with names passed as
  **variables**.
  Adding `branchProtectionRules` or `vulnerabilityAlerts` means widening the
  App first, or the whole batch fails. Alerts are read over REST instead.
- App auth is a hand-rolled RS256 JWT on golang-jwt (v5). All App
  permissions are read-only.

### Shared code ([shared code](docs/design.md#shared-code), [Terraform](docs/design.md#terraform-conventions))

- `internal/settings` ports appkit's secret resolution, and `internal/fetch`
  and `internal/mailer` started as market-agent's Python. Nothing else in the
  estate is Go yet, so they are this repo's own; a second Go app is the
  trigger to make them a shared module.
- `scripts/check-tf-standards.sh` is shared verbatim with four repos. The lock
  file carries hashes for linux_amd64, linux_arm64 and darwin_arm64.

### CI ([CI](docs/design.md#ci))

Thin callers of `jay-withers/workflows`, pinned by SHA. The required checks
(set in github-repos) are `pre-commit / Pre-commit`, `test / Test`,
`terraform / Terraform` and `terraform-plan`. `test / Test`
is ci-go (workflows' `go.yml`, job id `test`). CodeQL analyses `go` (autobuilt
with mise's Go) and `actions`. `cd-terraform` applies on merge unless the plan
deletes or replaces anything, which waits for a run by hand. `cd-tag` → `cd-publish` publishes and deploys `repoagent.zip` when app files changed.

## Decisions not to re-litigate

The rules above are decisions, each with its reasoning in
[docs/design.md](docs/design.md): the [move to
AWS](docs/design.md#the-move-to-aws), the [two-repo
split](docs/design.md#the-two-repo-split), [`make deploy` as aws
cli](docs/design.md#make-deploy-is-aws-cli-not-terraform-apply)
and the [Go port](docs/design.md#the-go-port). Read them before a review
proposes undoing one.

## Testing

`make test`. Tests never touch the network or AWS:

- **`t.Chdir` into an empty `t.TempDir()`**, so a developer's own `.env`
  cannot reach the suite: settings and secrets both read `.env` from the
  working directory.
- **`SSM_PARAMETER_PREFIX` and `STATE_TABLE` set empty**, and
  `settings.ParameterGetter` replaced where a test needs a secret, so a missing
  one fails rather than reaching AWS.
- `settings.Reset()` and `github.ResetCache()` around each test; the clock is
  `model.Now`, frozen where an age matters; `fetch.Sleep` replaced so retries
  don't wait.
- HTTP is faked with an `http.RoundTripper` on the `*http.Client` every call
  takes. `TRIAGE_MODEL` is unset unless a test switches triage on, and
  then `llm.Converse` is replaced.
- **The test RSA key is generated in process.** Never commit a PEM, even a
  throwaway, to a public repo (gitleaks flags even a fake `BEGIN PRIVATE KEY`).

The checks are pure functions, tested by constructing a snapshot directly with
no HTTP anywhere near the test. The golden test (`internal/scan`) drives the
whole scan from `testdata/golden/*/fixture.json`. Keep `testdata/golden`
excluded from the whitespace hooks: its files are compared byte for byte.

CI gates more inside `test / Test`: gofmt, vet, golangci-lint,
`go mod tidy -diff`, `-race`, and coverage. Total coverage of the module must
be at least 90%, and so must the lines a PR changes; the table is in the job
summary. Don't meet either floor with a test that only asserts a mock; test
the behaviour.

## Commit messages

Conventional Commits, enforced by commitlint at commit-msg time. The
`no-commit-to-branch` hook blocks direct commits to `main`.

## Repo settings

Branch protection and repository settings live in
[jay-withers/github-repos](https://github.com/jay-withers/github-repos), whose
`terraform.tfvars` doubles as the catalogue of every repo. A change there takes
effect on `make apply`, not on merge — and applying a required check that
nothing reports leaves every PR *pending* rather than failing it.
