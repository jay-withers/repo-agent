package github

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jay-withers/repo-agent/internal/fetch"
	"github.com/jay-withers/repo-agent/internal/jv"
	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/settings"
)

var clientLog = logging.Named("repoagent.github.client")

// PageSize is GitHub's maximum, so listing the estate is one request.
const PageSize = 100

// alertPages caps how far one repository's alerts are followed.
const alertPages = 10

// MaxFileChars caps what one repository contributes to the triage prompt.
const MaxFileChars = 8000

// ReleasePage is the newest releases read per repository.
const ReleasePage = 10

// DetailBatchSize is repositories per GraphQL request. GitHub answers 502 to a
// query still running after about ten seconds, which five repositories can exceed.
const DetailBatchSize = 3

// RenovateConfigPaths in Renovate's own precedence.
var RenovateConfigPaths = []string{
	"renovate.json",
	"renovate.json5",
	".github/renovate.json",
	".github/renovate.json5",
	".renovaterc",
	".renovaterc.json",
}

// InstallationRepos is every repository the App is installed on.
func InstallationRepos(client *http.Client) ([]map[string]any, error) {
	var repos []map[string]any
	for page := 1; ; page++ {
		headers, err := AuthHeaders(client)
		if err != nil {
			return nil, err
		}
		raw, err := fetch.GetJSON(client, settings.Get().GitHubAPIURL+"/installation/repositories", headers,
			fetch.Params{{"per_page", strconv.Itoa(PageSize)}, {"page", strconv.Itoa(page)}})
		if err != nil {
			return nil, err
		}
		payload := jv.Obj(raw)
		batch := jv.List(payload["repositories"])
		for _, r := range batch {
			if m := jv.Obj(r); m != nil {
				repos = append(repos, m)
			}
		}
		if len(repos) >= jv.IntOr(payload, "total_count", len(repos)) || len(batch) == 0 {
			break
		}
	}
	clientLog.Info(fmt.Sprintf("installation covers %d repositories", len(repos)))
	return repos, nil
}

// repoFragment is one alias per repository. branchProtectionRules and
// vulnerabilityAlerts are deliberately absent: a permission error fails the
// whole batch, where a REST read can skip a permission the App lacks.
const repoFragment = `
  r%[1]d: repository(owner: %[2]s, name: %[3]s) {
    nameWithOwner
    defaultBranchRef { name }
    %[4]s
    workflows: object(expression: "HEAD:.github/workflows") {
      ... on Tree {
        entries {
          name
          # The text, not just the name: whether an action is pinned to a commit
          # and which runner a job asks for are both answered by the contents and
          # by nothing else. Workflow files are small; a README is the thing worth
          # being careful about.
          object { ... on Blob { text } }
        }
      }
    }
    pullRequests(states: OPEN, first: 30, orderBy: {field: CREATED_AT, direction: ASC}) {
      totalCount
      nodes {
        number
        title
        url
        isDraft
        createdAt
        updatedAt
        author { login }
        # For ` + "`renovate.blocked_prs`" + `: BLOCKED is a required check failing (or
        # still running), DIRTY is a conflict. Needs only Pull requests: read,
        # unlike statusCheckRollup, which wants the Checks permission too.
        mergeStateStatus
      }
    }
    # Whether Renovate has ever opened a pull request here at all, which is a
    # different question from whether one is open now — a repository that has
    # never received a single update looks identical to a fully merged one if
    # you only count what is open.
    #
    # Ordered ASC rather than DESC: Renovate opens its first PR within days of
    # onboarding, so the *earliest* pull requests are where the evidence is,
    # and a repository with a long human history would push it off a DESC page.
    # ` + "`totalCount`" + ` is what makes the answer honest — where it exceeds the page,
    # absence proves nothing and ` + "`parse`" + ` returns None rather than False.
    # Author is the only field needed; nothing here is ever rendered.
    closedPullRequests: pullRequests(
      states: [MERGED, CLOSED], first: 30, orderBy: {field: CREATED_AT, direction: ASC}
    ) {
      totalCount
      nodes { author { login } }
    }
    # For ` + "`renovate.gone_quiet`" + `. GraphQL cannot order by mergedAt; a merged
    # PR's updatedAt is its merge or later, so this page holds the newest merges.
    mergedPullRequests: pullRequests(
      states: MERGED, first: 20, orderBy: {field: UPDATED_AT, direction: DESC}
    ) {
      nodes { author { login } mergedAt }
    }
    # One page of branches for ` + "`hygiene.stale_branches`" + `. Fifty rather than a
    # hundred because GraphQL scores the *potential* node count — 50 refs, each
    # with an open-PR count, across a three-repository batch is comfortably
    # inside the limit; ` + "`totalCount`" + ` lets the check say "at least" when it is
    # not the whole list.
    branches: refs(refPrefix: "refs/heads/", first: 50) {
      totalCount
      nodes {
        name
        target { ... on Commit { committedDate } }
        associatedPullRequests(states: OPEN) { totalCount }
      }
    }
    releases(first: %[5]d, orderBy: {field: CREATED_AT, direction: DESC}) {
      nodes { tagName publishedAt url isDraft isPrerelease }
    }
  }
`

// fileSelection is one alias per path: GraphQL has no "first of these that exists".
func fileSelection() string {
	var parts []string
	for i, path := range RenovateConfigPaths {
		parts = append(parts, fmt.Sprintf(`renovate%d: object(expression: "HEAD:%s") { ... on Blob { text } }`, i, path))
	}
	parts = append(parts,
		`readme: object(expression: "HEAD:README.md") { ... on Blob { text } }`,
		`tflock: object(expression: "HEAD:terraform/.terraform.lock.hcl") { ... on Blob { text } }`,
		`tflock_root: object(expression: "HEAD:.terraform.lock.hcl") { ... on Blob { text } }`,
		`dockerfile: object(expression: "HEAD:Dockerfile") { ... on Blob { text } }`,
		`makefile: object(expression: "HEAD:Makefile") { ... on Blob { text } }`,
		`precommit: object(expression: "HEAD:.pre-commit-config.yaml") { ... on Blob { text } }`,
		`commitlint: object(expression: "HEAD:commitlint.config.js") { ... on Blob { text } }`,
		// Two levels: azure-landingzone keeps a root per component under terraform/.
		// Tree entries aren't a connection, so they add nothing to the node count.
		`terraform: object(expression: "HEAD:terraform") { ... on Tree { entries { name object { ... on Blob { text } ... on Tree { entries { name object { ... on Blob { text } } } } } } } }`,
	)
	return strings.Join(parts, "\n    ")
}

// DetailQuery takes names as variables, never interpolated: `") { ... }` is a
// valid repository name and would otherwise rewrite the query.
func DetailQuery(batch []string) (string, map[string]any) {
	files := fileSelection()
	variables := map[string]any{}
	var fragments, signature []string
	for i, fullName := range batch {
		owner, name, _ := strings.Cut(fullName, "/")
		variables[fmt.Sprintf("o%d", i)] = owner
		variables[fmt.Sprintf("n%d", i)] = name
		fragments = append(fragments, fmt.Sprintf(repoFragment, i, fmt.Sprintf("$o%d", i), fmt.Sprintf("$n%d", i), files, ReleasePage))
		signature = append(signature, fmt.Sprintf("$o%d: String!, $n%d: String!", i, i))
	}
	query := fmt.Sprintf("query RepoDetails(%s) {\n%s\n}", strings.Join(signature, ", "), strings.Join(fragments, ""))
	return query, variables
}

// RepoDetails omits what it could not read, a failed batch or a null alias,
// so that costs those repositories their detail and never the run.
func RepoDetails(client *http.Client, fullNames []string) map[string]map[string]any {
	details := map[string]map[string]any{}
	for batch := range slices.Chunk(fullNames, DetailBatchSize) {
		data, err := detailBatch(client, batch)
		if err != nil {
			clientLog.Warn(fmt.Sprintf("detail query failed for %s: %s", strings.Join(batch, ", "), err))
			continue
		}
		for i, fullName := range batch {
			if node := jv.Obj(data[fmt.Sprintf("r%d", i)]); len(node) > 0 {
				details[fullName] = node
			} else {
				clientLog.Warn("no detail returned for " + fullName)
			}
		}
	}
	clientLog.Info(fmt.Sprintf("fetched detail for %d repositories", len(details)))
	return details
}

func detailBatch(client *http.Client, batch []string) (map[string]any, error) {
	query, variables := DetailQuery(batch)
	headers, err := AuthHeaders(client)
	if err != nil {
		return nil, err
	}
	raw, err := fetch.GraphQL(client, settings.Get().GitHubGraphQLURL, query, variables, headers)
	return jv.Obj(raw), err
}

// The App permissions GitHub calls "Code scanning alerts", "Issues", "Actions",
// "Secret scanning alerts", "Dependabot alerts" and "Secrets".
const (
	CodeScanningPermission   = "security_events"
	IssuesPermission         = "issues"
	ActionsPermission        = "actions"
	SecretScanningPermission = "secret_scanning_alerts"
	DependabotPermission     = "vulnerability_alerts"
	SecretsPermission        = "secrets"
)

// perRepo maps a repository whose page could not be read to nil ("could not tell").
// page says where each repository's page is; items finds the list in the reply.
func perRepo(client *http.Client, fullNames []string, permission, logMissing, logFailed string,
	page func(fullName string) (string, fetch.Params), items func(raw any) ([]any, bool)) (map[string][]any, error) {
	out, _, err := perRepoPages(client, fullNames, permission, logMissing, logFailed, page, items, 1)
	return out, err
}

// perRepoPages is perRepo following up to maxPages "next" links. more names the
// repositories with some left unread, at the cap or after a later page failed.
func perRepoPages(client *http.Client, fullNames []string, permission, logMissing, logFailed string,
	page func(fullName string) (string, fetch.Params), items func(raw any) ([]any, bool),
	maxPages int) (out map[string][]any, more map[string]bool, err error) {
	out, more = map[string][]any{}, map[string]bool{}
	ok, err := Permitted(client, permission)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		clientLog.Info(logMissing)
		return out, more, nil
	}
	for _, fullName := range fullNames {
		path, params := page(fullName)
		target := fmt.Sprintf("%s/repos/%s/%s", settings.Get().GitHubAPIURL, fullName, path)
		var all []any
		query := params
		for n := 1; ; n++ {
			headers, err := AuthHeaders(client)
			if err != nil {
				return nil, nil, err
			}
			raw, next, err := fetch.GetPage(client, target, headers, query)
			if err != nil {
				// Info: a 404 from a repository that never ran a scanner is normal.
				clientLog.Info(fmt.Sprintf(logFailed, fullName, err))
			}
			// A failed read is a nil raw, which is no list.
			list, isList := items(raw)
			if !isList {
				// After the first page, what was read is partial rather than unknown.
				more[fullName] = all != nil
				break
			}
			if all == nil {
				all = []any{}
			}
			all = append(all, list...)
			if next == "" {
				break
			}
			var found bool
			if query, found = nextParams(params, next); !found || n == maxPages {
				more[fullName] = true
				break
			}
		}
		out[fullName] = all
	}
	return out, more, nil
}

// nextParams is params plus whatever else the next link carries, its cursor. The
// link itself is not followed, so the token only goes to the API and
// hide_secret cannot be dropped. false when the link adds nothing.
func nextParams(params fetch.Params, link string) (fetch.Params, bool) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, false
	}
	query := u.Query()
	for _, p := range params {
		query.Del(p[0])
	}
	out := slices.Clone(params)
	for _, key := range slices.Sorted(maps.Keys(query)) {
		out = append(out, [2]string{key, query.Get(key)})
	}
	return out, len(query) > 0
}

func openPage(path string, extra ...[2]string) func(string) (string, fetch.Params) {
	return func(string) (string, fetch.Params) {
		return path, append(fetch.Params{{"state", "open"}, {"per_page", strconv.Itoa(PageSize)}}, extra...)
	}
}

func asList(raw any) ([]any, bool) {
	list, ok := raw.([]any)
	return list, ok
}

// listUnder finds the list in a reply that wraps it with a total.
func listUnder(key string) func(any) ([]any, bool) {
	return func(raw any) ([]any, bool) {
		list, ok := jv.Obj(raw)[key].([]any)
		return list, ok
	}
}

// CodeScanningAlerts is one page of open alerts per repository.
func CodeScanningAlerts(client *http.Client, fullNames []string) (map[string][]any, error) {
	return perRepo(client, fullNames, CodeScanningPermission,
		"App lacks the security_events permission; not reading code scanning alerts",
		"no code scanning alerts for %s: %s", openPage("code-scanning/alerts"), asList)
}

// OpenIssues is one page of open issues per repository; parse drops pull requests.
func OpenIssues(client *http.Client, fullNames []string) (map[string][]any, error) {
	return perRepo(client, fullNames, IssuesPermission,
		"App lacks the issues permission; not reading issues",
		"issues unavailable for %s: %s", openPage("issues"), asList)
}

// SecretScanningAlerts is each repository's open alerts. hide_secret
// keeps the secrets themselves out of the reply.
func SecretScanningAlerts(client *http.Client, fullNames []string) (map[string][]any, map[string]bool, error) {
	return perRepoPages(client, fullNames, SecretScanningPermission,
		"App lacks the secret_scanning_alerts permission; not reading secret scanning alerts",
		"could not read secret scanning alerts for %s: %s",
		openPage("secret-scanning/alerts", [2]string{"hide_secret", "true"}), asList, alertPages)
}

// DependabotAlerts is each repository's open alerts. The endpoint pages by
// cursor and rejects `page`.
func DependabotAlerts(client *http.Client, fullNames []string) (map[string][]any, map[string]bool, error) {
	return perRepoPages(client, fullNames, DependabotPermission,
		"App lacks the vulnerability_alerts permission; not reading Dependabot alerts",
		"could not read Dependabot alerts for %s: %s", openPage("dependabot/alerts"), asList, alertPages)
}

// ActionsSecrets is each repository's Actions secrets, names and dates only.
// GitHub allows 100 per repository, so one page is all of them.
func ActionsSecrets(client *http.Client, fullNames []string) (map[string][]any, error) {
	page := func(string) (string, fetch.Params) {
		return "actions/secrets", fetch.Params{{"per_page", strconv.Itoa(PageSize)}}
	}
	return perRepo(client, fullNames, SecretsPermission,
		"App lacks the secrets permission; not reading Actions secrets",
		"Actions secrets unavailable for %s: %s", page, listUnder("secrets"))
}

// LatestRuns is one page of each repository's newest runs on its default branch.
func LatestRuns(client *http.Client, defaultBranches map[string]string) (map[string][]any, error) {
	page := func(fullName string) (string, fetch.Params) {
		return "actions/runs", fetch.Params{{"branch", defaultBranches[fullName]}, {"per_page", strconv.Itoa(PageSize)}}
	}
	return perRepo(client, slices.Sorted(maps.Keys(defaultBranches)), ActionsPermission,
		"App lacks the actions permission; not reading workflow runs",
		"workflow runs unavailable for %s: %s", page, listUnder("workflow_runs"))
}

// CatalogueEntry is what the catalogue's ruleset enforces on one repository.
type CatalogueEntry struct {
	RequiredChecks map[string]bool
	CodeScanning   bool
}

// Catalogue is every repository github-repos declares. nil means "could not be
// read", which must never render as "every repository is unmanaged".
func Catalogue(client *http.Client) map[string]CatalogueEntry {
	cfg := settings.Get()
	text := fileAtHead(client, "Catalogue", "catalogue", cfg.CatalogueRepo, cfg.CataloguePath)
	if text == nil {
		return nil
	}
	entries := ParseCatalogueEntries(*text)
	clientLog.Info(fmt.Sprintf("catalogue declares %d repositories", len(entries)))
	return entries
}

// fileAtHead reads one file on another repository's default branch, or logs why
// not and returns nil: a missing input costs its checks, never the scan.
func fileAtHead(client *http.Client, queryName, what, repo, path string) *string {
	if repo == "" {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	query := fmt.Sprintf(`
    query %s($owner: String!, $name: String!, $path: String!) {
      repository(owner: $owner, name: $name) {
        object(expression: $path) { ... on Blob { text } }
      }
    }
    `, queryName)
	headers, err := AuthHeaders(client)
	if err != nil {
		clientLog.Warn(fmt.Sprintf("could not read the %s at %s: %s", what, repo, err))
		return nil
	}
	raw, err := fetch.GraphQL(client, settings.Get().GitHubGraphQLURL, query,
		map[string]any{"owner": owner, "name": name, "path": "HEAD:" + path}, headers)
	if err != nil {
		clientLog.Warn(fmt.Sprintf("could not read the %s at %s: %s", what, repo, err))
		return nil
	}
	text, ok := jv.Obj(jv.Obj(jv.Obj(raw)["repository"])["object"])["text"].(string)
	if !ok {
		clientLog.Warn(fmt.Sprintf("no %s file at %s:%s", what, repo, path))
		return nil
	}
	return &text
}

var (
	reposOpen   = regexp.MustCompile(`^repos\s*=\s*\{`)
	repoKey     = regexp.MustCompile(`^"([^"]+)"\s*=\s*\{\s*$`)
	contextLine = regexp.MustCompile(`\bcontext\s*=\s*"([^"]+)"`)
	codeScanOn  = regexp.MustCompile(`^code_scanning\s*=\s*true\b`)
)

// ParseCatalogueEntries is a brace-depth scan, not an HCL parser: it ignores
// what it does not recognise.
func ParseCatalogueEntries(text string) map[string]CatalogueEntry {
	entries := map[string]CatalogueEntry{}
	current := ""
	depth := 0
	inRepos := false
	for _, raw := range splitLines(text) {
		line, _, _ := strings.Cut(raw, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !inRepos {
			if reposOpen.MatchString(line) {
				inRepos, depth = true, 1
			}
			continue
		}
		if m := repoKey.FindStringSubmatch(line); depth == 1 && m != nil {
			current = m[1]
			entries[current] = CatalogueEntry{RequiredChecks: map[string]bool{}}
		} else if current != "" {
			if c := contextLine.FindStringSubmatch(line); c != nil {
				entries[current].RequiredChecks[c[1]] = true
			} else if codeScanOn.MatchString(line) {
				e := entries[current]
				e.CodeScanning = true
				entries[current] = e
			}
		}
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth <= 1 {
			current = ""
		}
		if depth <= 0 {
			break
		}
	}
	return entries
}
