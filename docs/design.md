# Design notes

State, infrastructure, secrets, the model's limits, the GitHub API, shared
code, the image, the Go port, CI and deploys: the reasoning behind each decision, and
the incidents that made it. Moved out of CLAUDE.md, which keeps the rules and
links here.

## History

One JSON document in a blob, read whole at the start of a run and written whole
at the end — `internal/state`. A blob rather than a table because there is no query to
serve, and a weekly job with `parallelism = 1` has no concurrent writer. Not
Postgres: market-agent has one, this does not need one for a few hundred rows.

It carries `{finding_id: {first_seen, repo, check, title}}` plus suppressions.
`repo/check/title` are stored only so a **resolved** finding can be named — once
it is resolved no check produces it, so nothing else describes it.

- **`Finding.id` is load-bearing.** A hash of `repo:check`, derived rather than
  stored so two scans of an unchanged repository agree. Change how it is
  computed and every finding in the estate reads as new for one week.
- **`first_seen` is deliberately not `age_days`.** One is how long the fact has
  been true (from a GitHub timestamp), the other how long we have known. Merging
  them would claim a missing LICENCE appeared the day the agent first ran.
- **Reconcile runs before triage**, so a suppressed finding never reaches
  DeepSeek: no point paying to prioritise something that will not be printed.
- **State is saved last, after the email, and only if it was sent.** A run that
  failed to send must not record its findings as seen, or the retry reports
  nothing as new. `render` never saves at all — otherwise `make run` twice would
  empty Monday's "new" section.
- Absent state degrades to "everything is new" and never fails the run, the same
  contract as triage.

**Suppressions are decisions, so they are recorded with a reason** — `--reason`
is required on `repoagent suppress`, not optional. An optional expiry exists
because most "we'll live with it" is really "not this quarter". An unparseable
expiry *expires* rather than lasting for ever, since a typo that silently
suppresses a finding permanently is the failure nobody notices. Expired and
orphaned rules are dropped on each run.

The operator commands (`state`, `suppress`, `unsuppress`) **report failure**,
unlike the scan: a silent no-op would leave someone believing they had
suppressed something, and they would find out next Monday.

**`STATE_CONTAINER_URL` lives in `common_env`, which is under
`ignore_changes`** — so Terraform will never push it to a running job. `make
deploy` sets it alongside `IMAGE_TAG` for exactly that reason. An existing job
picks it up on the next deploy, not on apply.

## The two-repo split

This repo owns its **Key Vault, managed identity and the job**. Its resource
group is github-repos' (`create_resource_groups`), read here by data source.
The Container Apps environment and Log Analytics workspace belong to
[`jay-withers/azure-container-apps`](https://github.com/jay-withers/azure-container-apps)
and are shared with every other project.

It resolves them **by name through a data source**, never
`terraform_remote_state` — no access to another repo's state, and the coupling
stays a convention. Two consequences:

- **A data source against a not-yet-applied platform fails at *plan* time.**
  That is why this repo plans `dev` alone rather than a dev/stg/prd matrix, and
  why there is only `backends/dev.hcl` and `environments/dev.tfvars`. Adding
  stg/prd means the platform must exist there first.
- **A job may live in a different resource group from its environment, but not
  a different region.** github-repos therefore creates the resource group in
  the environment's region, and jobs must set
  `location` explicitly where container apps inherit it.

This is the first tenant of that environment, so it is also the proof the split
works. If Azure ever objects to the cross-resource-group attachment, the
fallback is workloads in the platform resource group with this Key Vault
unchanged.

## The `command` decision — do not undo this

**The job sets no `command`. The Dockerfile's `ENTRYPOINT` owns the executable
name, and `args = ["scan"]` picks the subcommand.**

market-agent took a full outage from the opposite arrangement in September 2026:
`command = ["marketagent"]` sat under `lifecycle { ignore_changes }`, went stale
when the console script was renamed, and every workload crash-looped on
`exec: "investagent": executable file not found`. The Terraform had already been
corrected; the ignore meant no apply ever pushed it, and the az-cli deploy path
does not touch `command` at all. Two sources of truth for one string, only one
of them versioned with the code that defines it.

So:

- No `command` argument. The entrypoint ships inside the image, atomically with
  the code that defines the console script.
- `args` is **not** under `ignore_changes`. It changes rarely, and a subcommand
  that does not exist fails loudly with a usage error.
- `ignore_changes` covers `image` and `env` only.

`ignore_changes` takes the **whole `env` map** rather than `IMAGE_TAG`'s entry,
because indexing into a map-driven `dynamic` block by position would silently
shift if `common_env` gained or lost a key. The trade-off: changing any *other*
value in `common_env` needs a `make deploy` to land on a running revision —
`terraform plan` reports no diff even though the value it computes has moved.

## Secrets

Terraform owns the Key Vault and its RBAC but creates **no**
`azurerm_key_vault_secret`, and wires in **no native Key Vault secret
reference**. A revision carrying a reference hard-fails when the secret is
absent, whereas runtime resolution through `settings.secret()` keeps `apply`
independent of whether any secret exists yet. Do not "improve" this.

`make secrets` prints the `az keyvault secret set` commands. The values are set
out of band by whoever holds `Key Vault Secrets Officer`; the workload identity
gets read-only `Key Vault Secrets User` on its own vault, which is already
tightly scoped because the vault is per-project.

**`settings.secret()` reads the process environment, then `.env`, then Key
Vault.** That is what makes `make run` work with no Azure at all, and it is why
`.env.example` exists. Never commit a filled-in `.env` — `.gitignore` excludes
`.env` and `.env.*` and lets the template through.

**The `.env` step is explicit.** In the Python, pydantic-settings loaded
`.env` into the `Settings` class only, never into `os.environ`, so every
secret written to `.env` was once silently ignored and fell through to Key
Vault; jay-withers/appkit's `keyvault` fixed that by reading `.env` itself.
`internal/settings` is a port of appkit's rules, `.env` parser included (quoted
values may span lines, which the App's private key does): the environment,
then `.env`, then Key Vault. For a secret an empty variable falls through to
the next source; for a setting an explicitly empty variable wins. A required
secret the vault does not hold is an error, never an empty string.

Setting `KEY_VAULT_URI` in a local `.env` is a supported way to work: the secrets
then resolve from the real vault through your own `az login`, and no private key
is written to disk.

Secrets in use: `GITHUB-APP-ID`, `GITHUB-APP-PRIVATE-KEY`, `DIGEST-EMAIL-TO`,
`RESEND-API-KEY`, `DEEPSEEK-API-KEY`.

`DEEPSEEK-API-KEY` is read with `settings.OptionalSecret`, not `Secret`, so its
absence switches triage off rather than failing the run — the same pattern as
`DIGEST-EMAIL-TO`. That is what keeps `make run` working with no DeepSeek
account, and it means adding the key needs no redeploy. **`DIGEST-EMAIL-TO` must be plain ASCII** — Resend rejects a
`to` containing anything else with a 422, and market-agent lost a day's summary
to a value pasted with curly quotes, which are invisible in
`az keyvault secret show` output. Read the codepoints (`| cat -A`) when a send
fails on the address.

## The checks, and what the model is allowed to do

**Checks are pure `func(model.RepoSnapshot) []model.Finding` functions in
`internal/checks`, and they establish every fact the digest reports.** They do
no I/O, so each has its own unit tests that construct a snapshot directly. The
golden fixtures pin the shape of the output, not every check.
Keep them pure. The moment a check fetches something it needs a transport, and
the test suite stops being literals.

**`internal/llm` contributes `summary`, `themes` and `suggestions`, and
nothing else.** It cannot
add, remove or alter a finding. Three things enforce that rather than merely
asking for it:

- The reply is validated strictly (`llm.ParseReply`: types, lengths, at most
  three themes, no nulls), so malformed output is an error instead of prose
  pasted into an email.
- Returned finding ids are intersected with the ids that were sent, so an
  invented id is dropped.
- Findings the model omits are appended in their original order. **The set that
  goes in is the set that comes out.**

### Suggestions are opinion, and kept apart at every level

The advisory section exists because coded checks only ever cover what someone
thought to write. It is separated from findings **structurally, not by wording**:
a different field on `ScanResult`, a different section in the digest, excluded
from every total and from the subject line, and **never written to the state
document** — so no suggestion can ever become something the scanner remembers
having checked. `test_suggestions_are_not_written_to_state` pins the last one.

Invented repository names are dropped exactly as invented finding ids are, and
`MAX_SUGGESTIONS` caps the list — a wall of opinion buries the findings above it,
which is the one thing this section must not do. The prompt lists the checks that
already exist so the model does not re-suggest them.

**Reasoning tokens count against `MAX_OUTPUT_TOKENS` and are billed as output.**
1,500 was comfortable until suggestions were added, at which point the model
reasoned harder, hit the cap mid-JSON, and every run degraded to "triage failed"
with a validation error about a missing brace. The cap is now 4,000 and `_ask`
checks `finish_reason == "length"` first, so a truncation says so instead of
looking like malformed JSON. Output roughly quadrupled in cost — still under half
a cent.

This is the market-agent lesson in `internal/digest` applied structurally: given a
count and no table, a model will accurately report from what it was given that
nothing happened on a day three trades executed. The defence is not a better
prompt. Triage failure is caught and logged — the digest goes out unordered
with no commentary, because the findings are the product and the prose is
decoration.

**DeepSeek, not Anthropic.** The API is OpenAI-compatible, so the integration
is one `fetch.post_json` and the SDK this repo once planned for was never
added. Two consequences worth holding on to: DeepSeek is China-hosted and its
terms permit training on inputs, so `llm.PROMPT_FILE_BUDGET` is a privacy
control as much as a cost one; and only repositories that actually have a
finding get context in the prompt.

`deepseek-flash` rather than `deepseek-v4-pro` — ordering a list someone else
established is not a reasoning problem, and the pro model's thinking tokens bill
as output.

**Not `deepseek-chat`.** That was the first default here and it works, but it
appears in neither `GET /models` nor the pricing page: it is an undocumented
alias that resolves to `deepseek-flash`, which the response's own `model` field
reports. An alias nobody documents can be withdrawn without notice, and this job
would find out on a Monday. `llm._usage` records the model the API *served*, not
the one asked for, so a cost is never attributed to the wrong thing.

### Cost and balance in the footer

The digest footer carries `triage <model> · <in> (<cached>) / <out> · ~$<cost> ·
$<balance> left`. Two different kinds of number, deliberately marked differently:

- **The cost is an estimate**, prefixed `~`, computed from
  `llm.PRICES_USD_PER_MTOK` — a hand-maintained copy of someone else's price
  list, checked 2026-09-19. It will go stale silently.
- **The balance is not**, because it comes from `GET /user/balance`. That is the
  number to trust, and the reason the extra weekly request is worth making: a
  job that quietly stops triaging on a 402 is exactly the silent failure this
  agent exists to catch. Below `LowBalanceUSD` it logs a warning and the
  digest opens with a line giving the balance (`TriageUsage.LowBalance`); the
  subject does not change. The balance is also read when the call fails or
  there is nothing to triage, since a 402 is when it matters most; the footer
  then gives only the balance.

Cache hits cost **fifty times less** than misses, so the two are tracked
separately rather than as one `prompt_tokens`. Where a response omits the
breakdown everything counts as a miss, which over-estimates.

**Peak rates double everything**, and DeepSeek's peak window is 01:00-04:00 and
06:00-10:00 UTC on weekdays — and the scan's `0 18 * * 0` cron sits outside
them, because weekends are off-peak in full. It used to run `0 7 * * 1`, inside
the second window and billed at double; the schedule moved to measure Renovate
honestly, not to save a cost measured in tenths of a cent, and the halving came
free.
Chinese public holidays are also off-peak and are **not** modelled, so a run on
one is over-costed.

## GitHub API

**No search API, ever.** GitHub's search endpoints carry a far tighter
secondary rate limit than the core API and signal it with **403, not 429** —
four search calls per repository across eleven repositories tripped it within
seconds during design. `internal/fetch` therefore retries 403 as well, a
deliberate divergence from the market-agent code it was first copied from.

Everything needed comes from `GET /installation/repositories` plus a batched
GraphQL query. Requests are sequential on one client; secondary limits are
about burst and concurrency.

**The detail query batches three repositories per request.** GraphQL costs are
scored on the *potential* node count of the whole document, and GitHub answers
502 to a query still running after about ten seconds. At ten repositories a
batch took 9s or timed out, mostly on open pull requests' `mergeStateStatus`
and the `terraform/` tree; at five one still timed out; at three each took 2-6s.
Repository names go in as **variables**, never
interpolated: `") { evil }` is a legal GitHub repository name. Tree
`entries` (`.github/workflows`, and `terraform/` two levels deep for
`standard.drift`) are a list, not a connection, so they add nothing to that
score; they add response size and query time.

**`branchProtectionRules` and `vulnerabilityAlerts` are deliberately absent**
from that query. GraphQL reports a permission failure as an `errors` entry —
which `fetch.GraphQL` turns into an error that fails the whole batch, not just
the field — so adding either means widening the App first. Dependabot alerts
are read per repository over REST instead, like code scanning and secret
scanning alerts, issues, workflow runs and Actions secrets: a permission the
App lacks then costs only its own checks.

A failed batch, or a null alias, **degrades** the run for those repositories
alone. Each is marked unread (`DetailUnread`), because empty file fields would
otherwise read as files that don't exist: a digest once reported every
repository as having no Renovate config, README or CI. An unread repository
gets only the checks that need nothing from the query (`checks.withoutDetail`,
an allow-list, so a new check is silent there until added), its other findings
stay in state rather than reading as resolved, the model is not told about its
files, and the digest names it and says its releases are not listed. An unread
shared-workflows or template repository likewise keeps every repository's
`workflows.outdated_shared_workflows` or `standard.drift` finding. If every batch fails the digest still goes out,
naming every repository.

**GitHub App auth is hand-rolled on golang-jwt (v5).** Sign an RS256 JWT
(`iss` = app id, `iat` backdated 60s for clock skew, `exp` ≤ 600s or GitHub
401s) → `GET /app/installations` → `POST /app/installations/{id}/access_tokens`
→ a `ghs_…` token good for an hour, cached until two minutes before it
expires, with the permissions GitHub granted it (which is how the REST reads
know to skip a permission the App lacks). All App permissions are
read-only; it is installed on all repositories so a new repo is covered with no
config change.

## Shared code

The Python copied `fetch.py`, `mailer.py`, `telemetry.py` and `cli.py` from
market-agent and took secret resolution from jay-withers/appkit. The Go has
nothing to share them with, so each is a package here: `internal/fetch`,
`internal/mailer`, `cmd/repoagent` and `internal/settings` (a port of appkit's
`keyvault`, with its tests). Telemetry is gone; see
[The Go port](#the-go-port).

**Tripwire to revisit:** a second Go app in the estate. Then
`internal/settings` (and probably `internal/fetch`) become a shared Go module,
the Go counterpart of appkit, rather than a second copy.

`scripts/check-tf-standards.sh` is still shared verbatim with the other
Terraform repos. **Re-copy rather than diverge.**

## Docker

The image runs as **uid 10001, numerically** — a named `USER` trips hadolint's
DL3066, and a runtime enforcing `runAsNonRoot` has to resolve the user before
the container starts without being able to read the image's `/etc/passwd`.

**Two stages: the official `golang` image builds, distroless runs.** The
builder's tag is the exact patch of `mise.toml`'s `go` (Renovate's go preset
moves both in one PR), and it builds a static binary (`CGO_ENABLED=0`,
`-trimpath`). The runtime is `gcr.io/distroless/static-debian13`: CA
certificates, tzdata and `/etc/passwd`, no shell and no package manager. That
is a deliberate exception to the estate's rule that apps build on
dev-containers' `python-app`: the image has no Python, so there is nothing
for that base to provide, and a static binary needs nothing a distroless base
lacks. Both images are digest-pinned. The binary is
`/usr/local/bin/repoagent`, so `ENTRYPOINT ["repoagent"]` resolves on `PATH`
as the console script did.

Dockerfiles are linted by the hadolint binary pinned in `mise.toml` (the
upstream hook's `id: hadolint`), **not** through Docker, so linting needs no
daemon and works inside Claude Code's Bash sandbox.

**QEMU emulation swallowed the Python image's logging.** An amd64 image run
under emulation on arm64 exited 1 with **zero bytes** on both streams; the same
image built natively produced a full traceback. The Go binary has not been
seen to do that, but if a container fails silently, rebuild for the host
architecture before believing the code is at fault.

Only amd64 is built and pushed, because Container Apps runs nothing else.

## CI

Every workflow is a thin caller of a reusable workflow in
[`jay-withers/workflows`](https://github.com/jay-withers/workflows), pinned by
commit SHA with the tag as a comment. A change to how a job *works* belongs
there so every consuming repo picks it up.

Status check contexts are namespaced `<caller job id> / <reusable job name>`.
**Read them off `gh pr checks` rather than inferring them.** The required
checks — set in `github-repos`, not here — are `pre-commit / Pre-commit`,
`test / Test`, `terraform / Terraform`, `terraform-plan` and `container-build`.
`ci-container-build`'s **`container-build`** gate is a required check. The
workflow runs on every pull request; a `changes` job decides whether the image
build runs, and the gate passes when it was skipped and fails when it failed. It
used to be path-filtered on the trigger and so could not be required, which let
Renovate auto-merge a base image that could not build (Python 3.15, before the
port).

- **`test / Test` is ci-go**, workflows' `go.yml`: gofmt, vet, golangci-lint,
  `go mod tidy -diff`, the race-enabled suite and its golden tests. Go and
  golangci-lint come from `mise.toml` with `GOTOOLCHAIN=local`, so CI tests
  with the Go the Dockerfile's builder is pinned to. The job id `test` is what
  kept the required context unchanged through the port.
- **Coverage is gated at 90%, total and diff.** `coverage-min` and
  `diff-coverage` fail `test / Test` under 90%, measured across packages
  (`-coverpkg`); the table is in the job summary, with no PR comment, so the
  caller grants no `pull-requests: write`.
- **ci-codeql analyses `go` and `actions`.** Go is the one language CodeQL
  cannot read without building, so the shared workflow autobuilds it with
  mise's Go (workflows v1.38.0+).
- `ci-terraform` calls two shared workflows, the same split
  azure-container-apps uses: `validate` comes from `terraform.yml` and reports
  `terraform / Terraform`, and `plan` calls `terraform-deploy.yml` for dev,
  which comments the plan on the PR, behind the always-reporting
  `terraform-plan` gate. `terraform-deploy.yml` runs its job in the `dev`
  GitHub environment, where `github-repos` sets `AZURE_CLIENT_ID`,
  `AZURE_TENANT_ID` and `AZURE_SUBSCRIPTION_ID` and federates this repo's OIDC
  identity to `<repo prefix>:environment:dev`. Callers pass no credentials and
  can't gate on those variables, since a calling job outside the environment
  can't read them.
- **`cd-terraform` plans dev on merge to main and applies only when run by
  hand** (`workflow_dispatch`), through the same `terraform-deploy.yml`. A
  merge whose plan has changes opens a `terraform-pending` issue, which this
  agent's own `delivery.terraform_pending` check lists; the manual run applies
  exactly the plan it prints and closes it. The identity is
  Contributor and conditioned RBAC Administrator on `rg-repoagent-dev` (both
  from github-repos, which owns the group), so role assignments inside the
  group apply there too.
- **`cd-tag` mints a version on every merge, but `cd-publish` only rebuilds when
  `apps` content changed**, diffed against the previous release tag found with
  `git describe --tags --abbrev=0 HEAD^` rather than the push's own range — so
  an unreleased change carried by a push that minted no tag is still picked up
  later. A release version with no image published under it is expected, not a
  bug. `cd-publish`'s `deploy` job then runs `make deploy IMAGE_TAG=<release>` against dev through the shared `container-apps-deploy.yml` (OIDC in the `dev` GitHub environment; `cd-tag`'s `publish` job grants `id-token: write` for it). An apply that recreates a workload does not trigger it: re-run `cd-publish` with `workflow_dispatch` and the current tag.
- **A green publish is not evidence the tags are right — check the registry.**
  Both images are pushed under the release `vX.Y.Z` and the commit's short SHA,
  and neither tag is ever moved; Container Apps creates a revision only when
  the template changes, so a re-pushed moving tag would deploy nothing and
  report success.

## The Go port

repo-agent was written in Python and ported to Go in November 2026, mostly as
a learning exercise. It suited Go best of the estate's apps: a weekly job with
no web UI, made of REST and GraphQL calls, a signed JWT, pure checks and one
JSON blob. The port was built in place beside the Python (#193), proven
against it, and then replaced it (the cutover PR), so the job, the image name,
the Terraform and the required checks never moved.

**The goal was no visible change.** These all stayed the same:

- the digest's text and HTML;
- `Finding.id` (`sha256("repo:check")[:12]`);
- the state blob's JSON, so suppressions and first-seen dates survive the
  cutover;
- the CLI, the image name and the `ENTRYPOINT`;
- the DeepSeek prompt, byte for byte;
- the GraphQL query.

The decisions behind it:

- **Parity is proven, not argued.** `testdata/golden/<scenario>/fixture.json`
  describes the whole outside world: the installation, every REST and GraphQL
  answer, DeepSeek's reply, the prior state and the clock. Between them, the
  fixtures fire every check, and cover:

  - the tri-states;
  - repr-quoted PR titles;
  - truncation;
  - suppressions that are active, expired, unparseable and orphaned;
  - invented finding ids and suggestions;
  - a failed detail query.

  A Python script (removed at the cutover with the rest of the
  Python) ran the real Python scan on each fixture and wrote what came out:
  subject, text, HTML, prompt, system prompt, detail query and saved state.
  `internal/scan/golden_test.go` runs the Go scan on the same fixtures and
  compares every file byte for byte. They passed before the Python was
  deleted, and they stay as the suite's regression tests: **a change to the
  digest, the prompt, the query or the state document changes the golden
  file in the same PR**, on purpose and reviewed, since nothing can
  regenerate it now.
- **`internal/pyfmt` reproduces Python's formatting** wherever the Python's
  output depends on it:

  - `repr()` for quoted titles, including its choice of quote;
  - `{:,}`;
  - `str.splitlines()`, which splits on more than `\n`;
  - character, not byte, truncation;
  - `html.escape` (`&#x27;`, not Go's `&#39;`);
  - `json.dumps` with `ensure_ascii` in both the indented (state) and compact
    (prompt) forms;
  - `isoformat()`.

  Each rule is tested against strings CPython printed.
- **Logs keep Python's line format** (`2026-11-29 18:00:01,123 WARNING
  repoagent.fetch …`), through `internal/logging`'s `slog` handler, under
  the Python modules' logger names, so an error's signature in obsview
  survives the cutover. They are not JSON: obsview groups error lines by
  masking quoted values, so every JSON error line would mask to one
  signature.
- **Two deliberate differences from the Python**, both where the Python
  lost data:
  - A state document with a suppression missing its `reason`, or with
    `"version": 1.0`, is read. The Python refused the whole document, and
    the next scan then overwrote it, losing every suppression.
  - `selfcheck`'s failure line names the check and the error, not the
    Python's exception class, which Go errors do not have.
- **No App Insights export.** Go has no Azure Monitor OpenTelemetry distro,
  and nothing reads repo-agent's traces. The console logs still reach
  Log Analytics. The cutover dropped the connection string from Terraform's
  `common_env`; the job's `env` is under `ignore_changes`, so the running job
  keeps the unused variable until it is next recreated, and nothing reads it.
- **Secret resolution is a port of appkit's `keyvault`** (`internal/settings`):
  the environment, then `.env`, then Key Vault, with appkit's rule that an
  empty variable falls through. appkit is Python-only, so it stays here until
  a second Go app needs it, and then becomes a shared Go module.
- **The standard library, plus three dependencies**: `golang-jwt` for the App
  JWT, and the Azure SDK's `azidentity`, `azsecrets` and `azblob`. There is
  no GitHub client library; the query is the hand-written one.
- **Python quirks were ported faithfully, then fixed after the cutover.** The
  operator log line read `state updated: <id> suppressd` in the Python; the
  Go kept the typo while parity mattered and the cutover fixed it.
- **Python stays in `mise.toml`** only because pre-commit runs on it. Nothing
  in the app or the image uses it.

## `make deploy` is az cli, not terraform apply

The image and `IMAGE_TAG` are under `ignore_changes`, so a deploy moves
independently of a plan/apply cycle — no state lock, no plan of unrelated
drift, no stale local tfvars rolling the image backwards. `make deploy` resolves
the job name and resource group from `terraform output` and calls
`az containerapp job update --image ... --set-env-vars IMAGE_TAG=...`.
`--set-env-vars` updates only the name given and leaves every other env var
alone.

Terraform creates the job on dev-containers' `placeholder:latest` image,
which exits 0 at once inside a job, never on a guessed release tag: a tag nobody
pushed fails at revision start-up on an image pull, long after plan and apply
both report success. Until the first release's `make deploy`, and after any
apply that replaces the job, scheduled runs "succeed" doing nothing.

**Flip the GHCR package to public.** New packages default to private regardless
of repo visibility, and the job has no pull secret.

## Terraform conventions

`terraform/` is a deployable root configuration, not a reusable module.
`.terraform.lock.hcl` is committed and **must carry hashes for every platform
that runs Terraform**: `terraform providers lock -platform=linux_amd64
-platform=linux_arm64 -platform=darwin_arm64`. A lock file with arm64 hashes
only fails `pre-commit / Pre-commit` in CI on every PR, because CI runs amd64,
adds a hash during `init`, and the modified tracked file trips the hook.

**File layout is enforced** by `scripts/check-tf-standards.sh`, shared verbatim
with market-agent, azure-container-apps, terraform-root-aks and
azure-landingzone — a change here should be re-copied there. Variables are
split by whether they must be supplied: `variables.required.tf` and
`variables.optional.tf`.

**Comments and outputs earn their place.** Comment the non-obvious — a cost
trade-off, a provider quirk, a trap — not what the code already says.

The backend is **partial**: it prompts on a plain `terraform init` and fails
under `-input=false`, so anything not touching state uses `init -backend=false`.
