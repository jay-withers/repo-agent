# The checks

Why each check behaves as it does: the traps behind the estate, security,
workflow, delivery and Renovate checks, and the schedule they depend on. Moved
out of CLAUDE.md, which keeps the rules and links here.

## Exempting a repository

**A repository carrying any topic in `ignore_topics` is skipped entirely** — not
fetched, not checked, not sent to the model. Default: `no-scan,tutorial`.

A topic rather than a list of repository names or a state entry, because
`github-repos` already applies topics from its catalogue, so the exemption is
declared where the rest of a repository's configuration lives. `no-scan` is the
explicit marker for anything; `tutorial` is semantic — teaching material
genuinely should not be held to infrastructure standards.

`git-demo` is the case this exists for, and its catalogue entry already said so
in a comment: *"it will show up in repo-agent's digest as missing both —
expected, not a defect"*. It carries `tutorial`, so it now drops out with no
change to either repository.

**Exempt repositories are named in the digest, not merely counted.** An
exemption nobody can see is one nobody revisits, and a topic added by mistake
would otherwise silently drop a repository out of the digest for ever.

## Security alerts and secret age

**`security.open_code_scanning_alerts` reads open code scanning alerts from
every tool**: CodeQL, and Trivy's container image findings, which the shared
docker.yml uploads without failing a publish. The CodeQL workflow is green
whatever it finds and results land in a Security tab nobody
visits, so an alert can sit open for months behind a wall of passing checks.
That is exactly the "configured but not working" gap this agent exists for.

- **REST, per repository**, because GraphQL does not expose code scanning. One
  page of 100, `state=open`, every tool; a full page says "at least". The
  title names the tools (`CodeQL and Trivy`).
- **Needs the App's `Code scanning alerts: read` (`security_events`)
  permission**, which means an accepted re-approval on the installation.
  `auth.permitted` reads the token's own `permissions` grant and the fetch is
  skipped outright without it — probing would 403, and `fetch` retries 403 as a
  secondary rate limit, costing seconds per repository to learn nothing.
- **`CodeScanningAlerts` is a tri-state.** nil (no permission, a 404 because
  CodeQL has never run, any failure) stays silent; `()` is CodeQL having run and
  found nothing. A repository without CodeQL is not reported as clean.
- **Fetched independently of the detail query**, so a GraphQL failure does not
  cost the alerts, nor the reverse
  ([unread repositories](design.md#github-api)).
- **One finding per repository**, graded by the worst alert, naming rule ids and
  counts and **never file paths** — findings go to DeepSeek, and the location of
  an unfixed vulnerability is the part to keep out of that prompt.
  `test_the_detail_never_names_a_file` pins it.

**Secret scanning, Dependabot and Actions secrets** are read the same way: one
REST page per repository, skipped outright without the permission, and a
tri-state where nil stays silent.

- **`security.open_secret_scanning_alerts` (high)** needs `Secret scanning
  alerts: read`. It is the backstop for gitleaks, which runs only where someone
  ran `pre-commit install` and did not pass `--no-verify`. The request sets
  `hide_secret=true`, so the secret is never received, and only an alert's type
  and creation date are parsed: its location and URL never reach the model,
  state, logs or email.
- **`security.open_dependabot_alerts`** needs `Dependabot alerts: read`
  (`vulnerability_alerts`) and is graded as code scanning is. Where alerts are
  switched off GitHub answers 403, which `fetch` retries: a few wasted seconds
  per such repository, then silence.
- **`security.old_secrets`** needs `Secrets: read`, which returns names and
  dates, never values. A secret updated 12 months ago or more is low, 24 medium.

- **Both alert reads follow the `Link` header's `next` cursor**, up to 10 pages
  of 100, so a critical alert past the first page still grades the finding. "At
  least" means some were left unread: the cap, or a later page that failed.

**A repository with an open secret scanning alert sends no file contents to the
model**: the secret may be in its README, Dockerfile or Renovate config, and
findings quote those. Its prompt entry has none of the three, and each finding
without a `PromptDetail` sends a "withheld" line instead of its detail. This
reads the alerts, not the finding, so suppressing the finding changes nothing.
Where the alerts can't be read, nothing is withheld.

**What the triage model is sent for these is counts and severities**
(`PromptDetail`). Secret types, secret names, packages and the advisory ids of
unfixed vulnerabilities go in the email only, and titles hold counts, as they
reach the model and state too.

**Known gaps.** The age of the App's own private key isn't visible: no API an
installation can call reports it. Only repository secrets are aged, not
environment or Dependabot secrets, which need other permissions. GitHub's secret
scanning list leaves out generic (non-provider) patterns unless they are
requested by type, which this doesn't do, so those are neither reported nor a
reason to withhold files.

## Checking an estate that is already declared

`jay-withers/github-repos` holds a catalogue of every repository and applies
branch protection, required checks, description and topics from it. So a check
asking "does this repo have branch protection" would mostly re-report that
repo's own Terraform. **The useful inversion is coverage** — `estate.unmanaged`
asks what exists on GitHub that the catalogue does not declare, because nothing
is enforcing anything on those.

`InCatalogue` is a **tri-state**. nil means the catalogue could not be read
and must never render as "every repository is unmanaged", which is what a plain
boolean produces the first time the file moves. `catalogue_repo` empty switches
the check off entirely for the same reason.

`parse_catalogue` is a brace-depth scan, not a regex over the whole file: the
values contain nested blocks (`required_status_checks = [{ context = ... }]`)
and any pattern loose enough to find the repository keys also finds those. It is
deliberately not a real HCL parser — that would be a dependency for one check.

**A `.terraform.lock.hcl` never names a platform.** The first version of
`estate.incomplete_terraform_lock` searched for the literal `linux_amd64` and
consequently reported every Terraform repository in the estate, including this
one, whose lock is correct. Platform coverage is the **count of `h1:` hashes per
provider block** — one per platform locked — and `zh:` entries are the
registry's zip hashes, present regardless, so counting those proves nothing.
`test_platform_names_are_never_looked_for_in_a_lock_file` pins this.

**Lock files and workflows are read whole; only prompt-bound files are capped.**
`blobText` truncates at `MaxFileChars` (8,000 characters) by default, which once cut
terraform-root-aks's 9.7 KB lock inside its last block and reported a correct
lock as `tls (0 of 3)` every week. Workflows had the same problem: four in
`jay-withers/workflows` are over the cap. Neither ever reaches the model, so
both are read with `blobText(..., false)`; README, Dockerfile and Renovate config keep the cap.

**`estate.unreportable_required_check` compares the two halves of that
catalogue.** It reads `required_status_checks` out of the same block the
repository names come from, and asks whether any workflow in the repository can
produce each context. The failure it exists for is the worst one branch
protection has, and a silent one: a required check that never reports leaves
every pull request *pending* rather than failing it, so nothing merges except by
bypassing the ruleset — azure-landingzone required `terraform / Terraform` while
its workflows reported `ci-terraform`, and its Renovate backlog reached six
before anyone noticed the merges had all been bypasses.

It is deliberately half a check, because `<caller job id> / <reusable job name>`
has one half in another repository. Only the caller job id is verified; a
renamed job inside `jay-withers/workflows` would still slip through. Verifying
the far half means fetching that repository's workflows too — worth doing only
if that failure ever actually happens. Job ids are read with a regex on
two-space indentation rather than with a YAML dependency, the same trade as
`parse_catalogue` not being an HCL parser.

**`estate.unenforced_check` is the same comparison run backwards**, and it is
the half that actually happens. A repository is created from the template with
every workflow in place, and its catalogue entry is written before anyone reads
the context names off a pull request — so CI runs, goes red, and the pull
request merges anyway because nothing in the ruleset is waiting on it. With
`autoApprove` and platform auto-merge, no human ever sees the red tick.

It only ever recommends a job that reports on **every** pull request, because a
required check that sometimes does not report is worse than no required check at
all — the exact failure the mirror check exists for. Three exclusions carry that:

- a workflow with no `pull_request` trigger, which can never report on one;
- a `pull_request` trigger carrying `paths`/`paths-ignore`, which is why this
  repository's own `ci-container-build` is silent here rather than recommended;
- a job with a matrix, whose context carries the leg (`plan (dev)`) and cannot
  be reconstructed from the workflow text.

Two kinds of coverage count as enforced, and both came from one digest that
reported 20 of the estate's 25 findings wrongly:

- **A job a required job `needs`, directly or transitively.** The estate's
  always-reporting gates (`container-build`, `terraform-plan`) are required
  *instead of* the gated jobs behind them (`changes`, `build`, `plan`), and fail
  when those fail. Recommending the job behind a gate is recommending exactly
  the check the gate exists to avoid. `needs` is parsed in all three forms.
- **CodeQL, when the catalogue sets `code_scanning = true`.** The ruleset's code
  scanning rule blocks merges on new alerts, which is how this estate enforces
  CodeQL; it is never a required status check. Without the flag the finding
  says to set it, not to require `codeql / …`.

Run against this repository's own workflows it produces nothing, which is
the test that matters: those exclusions are what make the difference between
four correct recommendations on a fresh repository and four wrong ones here.

`RequiredChecks` is a **tri-state here too, and for a sharper reason than
elsewhere**: nil (catalogue unreadable, or the repository is absent from it —
`estate.unmanaged` owns the second) must stay silent, while an **empty slice is
a claim** — declared, requiring nothing — and is precisely the case this check
was written for. `unreportable_required_check`'s `if not required` conflates the
two harmlessly; this one must not.

Workflow **contents** are fetched, not just filenames, because whether an action
is pinned to a commit and which runner a job asks for are answered by the text
and nothing else. They are deliberately **not** sent to the triage prompt —
`llm._user_prompt` sends `workflow_names` — since a dozen workflow files per
repository would dominate it.

## Workflow, container and housekeeping checks

**`workflows.unscoped_token` accepts `permissions:` on every job as well as at
the top.** This repository's own `cd-tag.yml` has no top-level block, but every
job in it is scoped, which is just as tight. A check that only looked at column
0 would report the estate's own template. A single unscoped job is enough to
fire, because that job's token falls back to the repository default. A
workflow triggered **only** by `workflow_call` is skipped. A called workflow's
token is whatever its caller grants, and `jay-withers/workflows` leaves them
unscoped on purpose. The first survey of the estate reported three of them
until this exemption was added. Job
parsing is in `internal/checks/workflowtext.go`, shared with `estate`. Extend it there
instead of writing a second regex.

`workflows.pull_request_target_checkout` fires only when the workflow **also**
references `github.event.pull_request.head`. A bare `pull_request_target` is
legitimate (labelling, commenting). Running the author's code with the base
repository's secrets is not.

`workflows.outdated_shared_workflows` compares each repository's pins to
`SHARED_WORKFLOWS_REPO` (default `jay-withers/workflows`) with that
repository's latest release, which the detail query already fetched: the
highest `vX.Y.Z` among its newest ten releases published before the week's
Monday (00:00 UTC), drafts and prereleases skipped, not simply the newest
created. Renovate raises pin bumps on Mondays, so a later release is not yet
due: counting it reported most of the estate as behind on a Sunday. A week with
more than ten releases leaves none to compare with, and the check stays silent. The scan attaches it to every snapshot after the
merge, as it attaches the catalogue, so
the check stays pure. Only SHA pins carrying a `# vX.Y.Z` comment count, the
oldest decides, and the finding names the workflows holding it. **Patch lag is
silent**: Renovate moves these pins every week, so a patch behind is just
Monday. A minor behind is low, a major medium. Silent when the latest release
is unknown (the shared repository was not scanned or has no stable release), when nothing
is pinned, and on the shared repository itself.

`container.*` reads the **root `Dockerfile` only**, because that is the only
one fetched. Most of the estate passes both checks already, so they guard
against regressions in repositories that did not start from the template.

`hygiene.abandoned_prs` excludes Renovate's pull requests, which belong to
`stalled_prs`. That keeps any one pull request from being reported twice. It is
measured from `updatedAt`, not creation.

`Branches` is a **tri-state**, like `InCatalogue`. nil (the detail query did
not answer) stays silent. The page holds 50 refs, because GraphQL scores
*potential* nodes across the three-repository batch. `branch_total` lets the check
say "at least" when the page does not hold every branch.

## Drift from the repo standard

**`standard.drift` is a port of part of factory's `scripts/standard-check.py`, <!-- docs-check: ignore -->
and factory's script is the source of truth.** It checks every clone against
factory's `docs/repo-standard.md`; repo-agent carries the rules it can answer <!-- docs-check: ignore -->
from the files the detail query reads, so drift shows up in Monday's digest
without anyone running `make standard-check`. **Change a ported rule, its <!-- docs-check: ignore -->
wording, `SKIP` or `EXCEPTIONS` there, and change `internal/checks/standard.go`
in the same week**: the two must agree, and the tests mirror factory's
`scripts/tests/test_standard_check.py` case for case. <!-- docs-check: ignore -->

- **One low finding per repository** naming each rule id and its reason in
  factory's words, the first ten, then "and N more". The title lists the
  distinct rule ids.
- **DeepSeek sees only the rule ids and their counts.** The reasons name
  workflow files, jobs, Terraform paths and module sources, so the finding
  carries a `PromptDetail` the prompt sends instead; the email keeps the
  full detail. A module source is quoted without its userinfo or query
  string, either of which can hold a token.
- **Ported:** `makefile-targets`, `makefile-default`, `pre-commit-hooks`,
  `pre-commit-pin`, `renovate-extends` (a root `renovate.json`, read whole, that parses;
  `renovate.config_error` covers one that doesn't), `commitlint`,
  `workflow-timeout`, `workflow-concurrency` and `tf-module-pin`.
- **`commitlint` compares with template-repo-base's own file**, read by the
  same detail query when `TEMPLATE_REPO` (default
  `jay-withers/template-repo-base`) is scanned and attached to every snapshot,
  as the shared workflows' release is. No extra request; silent when the
  template wasn't read.
- **`tf-module-pin` reads `terraform/` two levels deep**: its files, and one
  level of subfolders, because azure-landingzone keeps a root per component.
  Factory walks the whole tree, so a module under a third level is factory's
  alone. Root `*.tf` aren't read, as factory doesn't read them.
- **Not ported**, because they need files the scan doesn't read or a git
  command: `files:*`, `claude-decisions`, `renovate-json`,
  `renovate-managers`, `workflow-name`, `workflow-permissions`,
  `workflow-pin`, `workflow-version`, `action-pin`, `docker-pin`,
  `tf-standards-script`, `tf-lock`, `tf-required-version`,
  `tf-provider-version` and the `app-*` rules. Several overlap checks this
  repo already has (`workflows.unpinned_actions`,
  `workflows.unscoped_token`, `container.unpinned_base_image`).
- **Skips and exceptions are factory's tables, copied.** `SKIP` leaves out
  git-demo, terraform-root-aks and market-agent whole (the first two carry
  an ignored topic anyway); `EXCEPTIONS` excuses renovate from
  `renovate-extends`, and its other entries cover rules not ported.
- **Every input is nil when unreadable**, and a nil file stays silent, as a
  missing one does in factory: the rule that a file must exist is
  `files:*`, not ported.
- **Its job parser is its own**, not `workflowtext.go`'s: factory's reads a
  file at whatever indent it uses, and agreeing with factory matters more
  here than sharing a regex.

## Delivery: what the shared workflows are waiting on

`checks.delivery` reads open issues that jay-withers/workflows opens:
`deploy-failed` (a deploy or apply on main failed; the next success closes it),
`build-failed` (a scheduled build of main failed to build or failed Trivy's
gate, so every PR's `container-build` fails with it; the next green build
closes it),
`terraform-pending` (cd-terraform planned changes on main that nobody has
applied; applying is a manual run, which closes it) and `deploy-pending` (a
release held from deploying; running cd-publish with its tag deploys it and
closes it). Creating any of them emails the owner once, and the digest is the weekly reminder of whatever is still open.

- **The label names are a contract** with the workflows; the constants in
  `internal/checks/delivery.go` must match them.
- **Issues come over REST** (`client.open_issues`, one page of 100 per repo),
  gated on the App's **Issues** permission exactly as code scanning is gated
  on `security_events`: without it nothing is requested and the checks stay
  silent. `/issues` lists pull requests too; `parse.issues` drops them.
- `OpenIssues` is a tri-state like `CodeScanningAlerts`: nil (no
  permission, or the request failed) must never read as "no failed deploys".

### Failing on main without an issue

`delivery.failing_on_main` (medium) covers the failures the label issues do
not: a CI or tag workflow that went red on the default branch and opened
nothing. The scan reads one page of runs per repository over REST
(`GET /repos/{r}/actions/runs?branch=<default>&per_page=100`), gated on the
App's **Actions** permission like the reads above, and `RunsOnMain` is a
tri-state: nil stays silent.

- **Each workflow's latest *finished* run decides**, keyed by its file path,
  not its display name. `failure`, `timed_out` and `startup_failure` are red;
  cancelled, skipped, neutral, action_required and unfinished runs are passed
  over, so a cancelled re-run does not hide a failure.
- Only the repository's own push, schedule and dispatch runs count: a fork's
  pull request from a branch named `main`, and any `pull_request` or
  `pull_request_target` run, are ignored. A workflow whose file is no longer in
  `.github/workflows` is ignored too; GitHub's own `dynamic/` workflows (CodeQL
  default setup) are kept.
- **The page is the newest 100 runs.** A workflow whose last run fell off it
  is unknown and reads as green.
- The age is how long it has been red: back to the oldest failure after the
  workflow's last success on the page, so the page caps it.
- **An open `deploy-failed` or `build-failed` issue hides only the workflows
  that open it**: callers of `terraform-deploy.yml`,
  `container-apps-deploy.yml` or `container-apps-deploy-stages.yml` for
  `deploy-failed`, callers of `docker.yml` that set `failure-issue` for
  `build-failed`. Those checks already report them; every other workflow is
  still reported.

## Renovate PRs that cannot merge

`renovate.blocked_prs` names Renovate PRs whose `mergeStateStatus` has been
BLOCKED (a required check failing) or DIRTY (conflicts) for 5 days. It exists
because `stalled_prs` reports a *backlog*, which reads like a schedule problem,
while a blocked PR is broken: auto-merge will never take it, and Renovate
rebases it every week for ever. The lock-file maintenance PRs sat exactly like
this for a month in four repositories, failing pre-commit on a terraform-docs
rewrite, and every transitive dependency they carried, CVE fixes included,
stayed frozen. The digest said "not being merged" each week and never said why.

- `mergeStateStatus` needs only Pull requests: read. `statusCheckRollup` would
  say more but wants the Checks permission too, and a permission failure in
  GraphQL fails the whole detail batch.
- **5 days, coupled to the Sunday scan** like `BacklogMinAgeDays`: Monday's
  batch is 5-6 whole days old at Sunday 18:00. It was a week, which missed
  that batch every time and named it the Sunday after: security-testing#32
  and terraform-root-aks#91 first appeared at 13 and 12 days (November 2026).
  Still far longer than a check run, so a PR whose checks are merely running
  never counts.
- `stalled_prs` skips blocked PRs, so each PR is reported once.

## Onboarded is not activated

`renovate.never_opened_a_pr` exists because the other four Renovate checks all
pass on a repository that has never received a single dependency update. A repo
created from the template carries a config (so `missing_config` passes), commits
it directly rather than onboarding (no PR for `onboarding_unmerged`), has
nothing open (`stalled_prs` sees nothing) and extends the shared preset
(`default_config_only` is satisfied). Everything is green and nothing has ever
been updated.

Four repositories were in that state at once — `gym-log`, `finances`,
`azure-container-apps` and `repo-agent` itself — each showing **onboarded**
rather than **activated** in Mend's portal, each with a full Dependency
Dashboard and seven updates parked under *Awaiting Schedule*. Renovate had run
and detected everything; it had simply never had a job land inside the preset's
`before 6am on monday` window. (That window is now all of Monday, for exactly
this reason: security-testing went months without one Renovate PR.)
`updateNotScheduled: true` means it rebases
existing branches at any hour, so only *creation* is confined to those six
hours a week — which is why market-agent's PRs were created at 00:55 and 05:34
but rebased at 16:06 and 19:01.

Two operator notes worth keeping:

- On the Dependency Dashboard, **`Create all awaiting schedule PRs at once` is
  the checkbox that works**. `Check this box to trigger a request for Renovate
  to run again` does not: the run re-evaluates the schedule, finds it is not
  Monday morning, and parks everything again. The existence of two separate
  checkboxes is the proof.
- `RenovatePREver` is a **tri-state**, for the same reason `InCatalogue` is.
  The closed-PR history is one 30-node page, so a repository with a long human
  history fills it with human pull requests. nil means the page could not
  answer, and must never render as "Renovate has never run" — that would report
  the estate's busiest repositories as its deadest.

**The check only ever fires once per repository.** The moment Renovate opens its
first PR it goes quiet for good, so it catches a repository that never started,
not one that dies later — `stalled_prs` is the check for that. Dead-since-birth
is the case worth the finding, because nothing else in the estate will ever
mention it.

## The Dependency Dashboard, and Renovate going quiet

Renovate reports its own trouble in issues, which the agent already reads for
[delivery](#delivery-what-the-shared-workflows-are-waiting-on), so the same
one page of open issues answers these:

- `renovate.config_error` (high) is Renovate's own *Action Required: Fix
  Renovate Configuration* issue (authored by Renovate, like the Dashboard). While it is open Renovate does nothing in the
  repository, so every other Renovate check there is describing a corpse.
- `renovate.dashboard_problems` reads the Dependency Dashboard issue's
  `## Repository problems` section (high: a `WARN:`/`ERROR:` line about the
  whole run, such as missing vulnerability-alert access) and its `## Errored`
  section (medium: single updates that failed and will be retried).
- `renovate.pending_approval` (low) names the updates under `## Pending
  Approval`, which open no PR until someone ticks them.
- **Only the Dashboard keeps its text.** `parse.issues` keeps an issue's body
  only when it is titled *Dependency Dashboard* and authored by Renovate, and
  the checks pass on only the problem lines and update titles (HTML comments
  and checkboxes stripped, "create all" buttons dropped), never the rest of
  the Dashboard: findings go to DeepSeek.

`renovate.gone_quiet` (low) catches the repository that worked and then
stopped, which `never_opened_a_pr` cannot see by design. The detail query reads
the 20 most recently updated merged PRs (GraphQL cannot order by `mergedAt`;
updated is merged or later) with author and `mergedAt`. It fires when the
newest Renovate-authored merge is 28+ days old. With no Renovate merge on the
page it fires only when the page is not full (it holds every merge) and
Renovate is known to have opened a PR here; a full page or an unknown history
proves nothing, so it stays silent. It is also silent where the page could not
be read, the repository is younger than 28 days, onboarding is unmerged, or
Renovate never opened a PR at all (those are other checks' findings).

`renovate.security_pr_open` (high) names a Renovate PR whose title ends
`[SECURITY]` (Renovate's suffix for a vulnerability fix) once it is 2 days
old: auto-merge should have taken it by then.

## The Renovate freeze reminder

`renovate.freeze_in_place` (low) is reported once, on the shared preset's own
repository. The scan reads `FREEZE_PATH` (default `terraform.json`) from
`FREEZE_REPO` (default `jay-withers/renovate`) with one small GraphQL query,
as it reads the catalogue, and only when that repository is in the scan. Each
`packageRule` with `enabled: false` whose description starts `Freeze` is
summarised (`hashicorp/**`, `terraform (mise)`, `lockFileMaintenance
(terraform)`), and the first sentence of each distinct description is quoted
(capped at 160 characters), since the description is where the preset says
what lifts the freeze. Other disabled rules are not freezes and are ignored. An
unreadable file is logged and silent; it never fails the scan. The finding
exists so a deliberate hold cannot become a forgotten one.

## The scan runs on Sunday, and that is load-bearing

The estate's shared preset (`github>jay-withers/renovate`) opens pull requests
`on monday` (it was `before 6am on monday` until October 2026) and throttles
them with `prHourlyLimit: 4`. The scan's
cron used to be `0 7 * * 1`, which meant **the agent observed every repository
at its weekly peak open-PR count**, one hour after a week of updates landed in
one burst.

`renovate.stalled_prs` reported market-agent every Monday because of this. Six
PRs were open at 07:00; all had been merged by `renovate[bot]` through platform
auto-merge by that evening, each within two minutes of Renovate rebasing it.
The spread that made it look manual is `strict_required_status_checks_policy`
on the ruleset: branches must be up to date, so one merge invalidates every
other open PR and the queue drains at one per Renovate run.

The cron is now `0 18 * * 0` — Sunday evening, the point of **maximum** drain,
six days after the burst rather than one hour into it. A Renovate PR still open
then has genuinely failed to merge, which is the only thing this check ever
wanted to know. The digest still arrives for Monday morning. Two side effects
worth knowing:

- **Sunday is off-peak for DeepSeek**, which bills peak rates on weekdays only,
  so triage now costs half what it did. That was not the reason to move and is
  not a reason to move back.
- **`BacklogMinAgeDays` is coupled to the cron.** At `0 7 * * 1` it had to be
  a week or every healthy repository read as backlogged; on Sunday it is 2,
  because a batch that never merged is six days old when the scan sees it.
  Move the cron and this number moves with it, in the same direction — too high
  on a Sunday scan and a week's failed batch is missed entirely. The same holds
  for `BlockedPRDays` (5).

The count itself is measured against the preset's `prConcurrentLimit: 20`,
**not** Renovate's default of 10.
