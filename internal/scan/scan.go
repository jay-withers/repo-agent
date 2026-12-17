// Package scan is the job. Reconcile runs before triage, so a suppressed
// finding is never sent to DeepSeek. State is saved last, and only if the
// email was sent: a failed send must not record findings as seen.
package scan

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jay-withers/repo-agent/internal/checks"
	"github.com/jay-withers/repo-agent/internal/digest"
	"github.com/jay-withers/repo-agent/internal/github"
	"github.com/jay-withers/repo-agent/internal/llm"
	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/mailer"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
	"github.com/jay-withers/repo-agent/internal/state"
)

var log = logging.Named("repoagent.jobs.scan")

var severityRank = map[string]int{"high": 0, "medium": 1, "low": 2}

func rank(s string) int {
	if r, ok := severityRank[s]; ok {
		return r
	}
	return 9
}

// Run with sendEmail=false is `render`: everything but the send and the save.
func Run(client *http.Client, sendEmail bool) (model.ScanResult, error) {
	repos, ignored, err := snapshots(client)
	if err != nil {
		return model.ScanResult{}, err
	}
	found := findings(repos)

	prior, err := state.Load()
	if err != nil {
		if sendEmail {
			return model.ScanResult{}, fmt.Errorf("could not read state: %w", err)
		}
		log.Warn(fmt.Sprintf("could not read state, treating every finding as new: %s", err))
	}
	reconciled := state.Reconcile(prior, found, unknowable(repos), model.Now())
	log.Info(fmt.Sprintf("%d finding(s): %d new, %d resolved, %d suppressed",
		len(reconciled.Findings), len(reconciled.New()), len(reconciled.Resolved), len(reconciled.Suppressed)))

	triaged, err := llm.Triage(client, reconciled.Findings, repos)
	if err != nil {
		return model.ScanResult{}, err
	}

	tag := "unknown"
	if v, ok := os.LookupEnv("IMAGE_TAG"); ok {
		tag = v
	}
	resolved := make([]model.Resolved, len(reconciled.Resolved))
	for i, k := range reconciled.Resolved {
		resolved[i] = model.Resolved{Repo: k.Repo, Title: k.Title}
	}
	result := model.ScanResult{
		Repos:           repos,
		Findings:        triaged.Findings,
		ImageTag:        tag,
		Summary:         triaged.Summary,
		Themes:          triaged.Themes,
		Usage:           triaged.Usage,
		Suggestions:     triaged.Suggestions,
		Ignored:         ignored,
		Resolved:        resolved,
		SuppressedCount: len(reconciled.Suppressed),
		Shipped:         shippedThisWeek(repos, model.Now()),
	}
	if !sendEmail {
		return result, nil
	}

	outcome, err := mailer.Send(client, digest.Subject(result), digest.HTML(result), digest.Text(result))
	if err != nil {
		return result, err
	}
	log.Info(fmt.Sprintf("scanned %d repositories, %d finding(s), email %s",
		len(repos), len(triaged.Findings), outcome.Status))
	switch outcome.Status {
	case "skipped":
		return result, nil
	case "failed":
		return result, fmt.Errorf("the digest email was not sent: %s", outcome.Error)
	}
	if err := state.Save(reconciled.State); err != nil && !errors.Is(err, state.ErrNoStore) {
		return result, fmt.Errorf("could not save state, so the next run will repeat this one's news: %w", err)
	}
	return result, nil
}

// snapshots: each input fails independently; only the REST listing is fatal.
func snapshots(client *http.Client) ([]model.RepoSnapshot, []model.Ignored, error) {
	raw, err := github.InstallationRepos(client)
	if err != nil {
		return nil, nil, err
	}
	exempt := settings.Get().IgnoredTopics()
	var repos []model.RepoSnapshot
	var ignored []model.Ignored
	for _, r := range raw {
		repo := github.RepoSnapshot(r)
		matched := ""
		for _, t := range repo.Topics {
			if exempt[strings.ToLower(t)] {
				matched = t
				break
			}
		}
		if matched != "" {
			ignored = append(ignored, model.Ignored{FullName: repo.FullName, Topic: matched})
		} else {
			repos = append(repos, repo)
		}
	}
	if len(ignored) > 0 {
		noun := "ies"
		if len(ignored) == 1 {
			noun = "y"
		}
		parts := make([]string, len(ignored))
		for i, x := range ignored {
			parts[i] = fmt.Sprintf("%s (%s)", x.FullName, x.Topic)
		}
		log.Info(fmt.Sprintf("ignoring %d repositor%s by topic: %s", len(ignored), noun, strings.Join(parts, ", ")))
	}

	var wanted []string
	branches := map[string]string{}
	for _, r := range repos {
		if !r.Archived {
			wanted = append(wanted, r.FullName)
			branches[r.FullName] = r.DefaultBranch
		}
	}

	// orNothing: a failed read costs its checks, never the scan.
	orNothing := func(what string, pages map[string][]any, err error) map[string][]any {
		if err != nil {
			log.Warn(fmt.Sprintf("%s unavailable, continuing without them: %s", what, err))
			return map[string][]any{}
		}
		return pages
	}
	pages, err := github.CodeScanningAlerts(client, wanted)
	alerts := orNothing("code scanning alerts", pages, err)
	pages, moreSecrets, err := github.SecretScanningAlerts(client, wanted)
	secretAlerts := orNothing("secret scanning alerts", pages, err)
	pages, moreDependabot, err := github.DependabotAlerts(client, wanted)
	dependabot := orNothing("Dependabot alerts", pages, err)
	pages, err = github.ActionsSecrets(client, wanted)
	secrets := orNothing("Actions secrets", pages, err)
	pages, err = github.OpenIssues(client, wanted)
	issues := orNothing("issues", pages, err)
	pages, err = github.LatestRuns(client, branches)
	runs := orNothing("workflow runs", pages, err)
	presetRepo := settings.Get().FreezeRepo
	var freeze *model.Freeze
	if presetRepo != "" && slices.ContainsFunc(wanted, func(n string) bool { return strings.EqualFold(n, presetRepo) }) {
		freeze = github.RenovateFreeze(client)
	}
	for i := range repos {
		repos[i].CodeScanningAlerts = github.ParseAlerts(alerts[repos[i].FullName])
		repos[i].SecretAlerts = github.ParseSecretAlerts(secretAlerts[repos[i].FullName])
		repos[i].DependabotAlerts = github.ParseDependabotAlerts(dependabot[repos[i].FullName])
		repos[i].SecretAlertsMore = moreSecrets[repos[i].FullName]
		repos[i].DependabotAlertsMore = moreDependabot[repos[i].FullName]
		repos[i].ActionsSecrets = github.ParseActionsSecrets(secrets[repos[i].FullName])
		repos[i].OpenIssues = github.ParseIssues(issues[repos[i].FullName])
		repos[i].RunsOnMain = github.ParseRuns(runs[repos[i].FullName])
		if strings.EqualFold(repos[i].FullName, presetRepo) {
			repos[i].RenovateFreeze = freeze
		}
	}

	details := github.RepoDetails(client, wanted)
	declared := github.Catalogue(client)
	for i, r := range repos {
		merged := github.MergeDetail(r, details[r.FullName])
		merged.DetailUnread = !r.Archived && details[r.FullName] == nil
		if declared != nil {
			entry, ok := declared[r.Name]
			merged.InCatalogue = model.Ptr(ok)
			if ok {
				required := make([]string, 0, len(entry.RequiredChecks))
				for c := range entry.RequiredChecks {
					required = append(required, c)
				}
				sort.Strings(required)
				merged.RequiredChecks = &required
				merged.CodeScanningEnforced = model.Ptr(entry.CodeScanning)
			}
		}
		repos[i] = merged
	}
	attachSharedWorkflows(repos, settings.Get().SharedWorkflowsRepo)
	attachCanonicalCommitlint(repos, settings.Get().TemplateRepo)
	return repos, ignored, nil
}

// unknowable says which remembered findings this run could not have found again:
// an unread repository's, and those compared against an unread repository.
func unknowable(repos []model.RepoSnapshot) func(state.KnownFinding) bool {
	unread := map[string]bool{}
	for _, r := range repos {
		if r.DetailUnread {
			unread[strings.ToLower(r.FullName)] = true
		}
	}
	comparedWith := map[string]string{
		"workflows.outdated_shared_workflows": settings.Get().SharedWorkflowsRepo,
		"standard.drift":                      settings.Get().TemplateRepo,
	}
	return func(k state.KnownFinding) bool {
		return unread[strings.ToLower(k.Repo)] || unread[strings.ToLower(comparedWith[k.Check])]
	}
}

// attachSharedWorkflows gives every snapshot the shared workflows' highest
// stable release out before this week's Monday, read from that repository's own
// snapshot, so the check stays pure. Renovate raises pin bumps on Mondays.
func attachSharedWorkflows(repos []model.RepoSnapshot, sharedRepo string) {
	i := slices.IndexFunc(repos, func(r model.RepoSnapshot) bool { return strings.EqualFold(r.FullName, sharedRepo) })
	if i < 0 {
		return
	}
	var latest *model.Release
	var highest checks.Version
	today := model.Now().UTC().Truncate(24 * time.Hour)
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	for j, rel := range repos[i].Releases {
		v, ok := checks.ParseVersion(rel.Tag)
		due := rel.PublishedAt == nil || rel.PublishedAt.Before(monday)
		if ok && due && !rel.Draft && !rel.Prerelease && (latest == nil || slices.Compare(v[:], highest[:]) > 0) {
			latest, highest = &repos[i].Releases[j], v
		}
	}
	if latest == nil {
		return
	}
	shared := &model.SharedWorkflows{Repo: repos[i].FullName, Latest: latest.Tag}
	for j := range repos {
		repos[j].SharedWorkflows = shared
	}
}

// attachCanonicalCommitlint gives every snapshot the template's commitlint.config.js,
// read from the template's own snapshot, so the check stays pure.
func attachCanonicalCommitlint(repos []model.RepoSnapshot, templateRepo string) {
	i := slices.IndexFunc(repos, func(r model.RepoSnapshot) bool { return strings.EqualFold(r.FullName, templateRepo) })
	if i < 0 || repos[i].CommitlintConfig == nil {
		return
	}
	for j := range repos {
		repos[j].CanonicalCommitlint = repos[i].CommitlintConfig
	}
}

// findings is a stable sort, as the Python's was.
func findings(repos []model.RepoSnapshot) []model.Finding {
	var out []model.Finding
	for _, r := range repos {
		out = append(out, checks.RunAll(r)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank(a.Severity) != rank(b.Severity) {
			return rank(a.Severity) < rank(b.Severity)
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Check < b.Check
	})
	return out
}

// ShippedWindow is how far back "Shipped this week" looks from the run.
const ShippedWindow = 7 * 24 * time.Hour

// shippedThisWeek is every release published in the window before now, by repository.
func shippedThisWeek(repos []model.RepoSnapshot, now time.Time) []model.Shipped {
	var out []model.Shipped
	for _, r := range repos {
		inWindow := func(rel model.Release) bool {
			return rel.PublishedAt != nil && !rel.PublishedAt.Before(now.Add(-ShippedWindow))
		}
		var recent []model.Release
		for _, rel := range r.Releases {
			if inWindow(rel) && !rel.Draft && !rel.Prerelease {
				recent = append(recent, rel)
			}
		}
		if len(recent) > 0 {
			// A full page whose oldest is still this week may not be the whole week.
			more := len(r.Releases) == github.ReleasePage && inWindow(r.Releases[len(r.Releases)-1])
			out = append(out, model.Shipped{Repo: r.FullName, Releases: recent, More: more})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}
