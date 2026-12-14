// Package model holds what the checks may see about a repository, and what
// they report. A nil pointer means "could not tell" and must stay silent in
// every check; a pointer to an empty slice is "read, and there were none".
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Now is a variable so tests can freeze it.
var Now = func() time.Time { return time.Now().UTC() }

// PullRequest is one open pull request, as much of it as the checks need.
type PullRequest struct {
	Number    int
	Title     string
	Author    string
	CreatedAt *time.Time
	URL       string
	Draft     bool
	// Last activity of any kind: what "abandoned" is measured by.
	UpdatedAt *time.Time
	// Empty where unknown.
	MergeState string
	// Set only on the merged pull requests in RepoSnapshot.MergedPRs.
	MergedAt *time.Time
}

// IsRenovate accepts the login with and without `[bot]`: REST and GraphQL differ.
func (p PullRequest) IsRenovate() bool { return IsRenovateLogin(p.Author) }

// IsRenovateLogin is IsRenovate's rule for a bare login.
func IsRenovateLogin(login string) bool {
	l := strings.TrimSuffix(strings.ToLower(login), "[bot]")
	return l == "renovate" || l == "renovate-bot"
}

// Branch is one branch, as much of it as hygiene.stale_branches needs.
type Branch struct {
	Name        string
	CommittedAt *time.Time
	HasOpenPR   bool
}

// Workflow text never reaches the triage prompt; only the name does.
type Workflow struct {
	Name string
	Text string
}

// File is one file read from the default branch, by its path in the repository.
type File struct {
	Path string
	Text string
}

// CodeScanningAlert is one open code scanning alert.
type CodeScanningAlert struct {
	Number    int
	Rule      string
	Severity  string
	CreatedAt *time.Time
	URL       string
	Tool      string
}

// SecretScanningAlert is all that is read of one open secret scanning alert:
// never the secret, where it is, or the alert's URL.
type SecretScanningAlert struct {
	Type      string
	CreatedAt *time.Time
}

// DependabotAlert is one open Dependabot alert.
type DependabotAlert struct {
	Package   string
	GHSA      string
	Severity  string
	CreatedAt *time.Time
}

// ActionsSecret is a repository's Actions secret: GitHub never returns its value.
type ActionsSecret struct {
	Name      string
	UpdatedAt *time.Time
}

// DashboardTitle is the title Renovate gives its Dependency Dashboard issue.
const DashboardTitle = "Dependency Dashboard"

// Issue is one open issue, as much of it as the checks need.
type Issue struct {
	Number    int
	Title     string
	Labels    []string
	CreatedAt *time.Time
	URL       string
	Author    string
	// Kept only for Renovate's Dependency Dashboard: nothing else needs an issue's text.
	Body string
}

// Freeze is the shared Renovate preset's "Freeze" rules and the file they live in.
type Freeze struct {
	Path  string
	Rules []FreezeRule
}

// FreezeRule is what one rule holds back, and the first sentence of its description.
type FreezeRule struct {
	What string
	Why  string
}

// Release is one published release.
type Release struct {
	Tag         string
	PublishedAt *time.Time
	URL         string
	Draft       bool
	Prerelease  bool
}

// WorkflowRun is one Actions run on the default branch.
type WorkflowRun struct {
	Workflow string
	// The workflow file, `.github/workflows/<file>`, or `dynamic/...` for GitHub's own.
	Path       string
	Event      string
	HeadRepo   string
	Conclusion string
	CreatedAt  *time.Time
	URL        string
}

// SharedWorkflows is the reusable-workflows repository and its latest release tag that
// Renovate has had a Monday to raise.
type SharedWorkflows struct {
	Repo   string
	Latest string
}

// RepoSnapshot is everything the checks may see. Checks are pure functions of it.
type RepoSnapshot struct {
	Name          string
	FullName      string
	Description   *string
	DefaultBranch string
	Archived      bool
	PushedAt      *time.Time
	CreatedAt     *time.Time
	Topics        []string
	HasLicense    bool
	HasReadme     bool
	URL           string
	Private       bool

	// The detail query did not answer for this repository, so the fields below
	// from it are unread, not absent.
	DetailUnread bool
	// From the GraphQL detail query.
	RenovateConfig     *string
	RenovateConfigPath *string
	Readme             *string
	Dockerfile         *string
	Workflows          []Workflow
	TerraformLock      *string
	// The files factory's standard-check reads; nil when unreadable or absent.
	RenovateJSON     *string
	Makefile         *string
	PreCommitConfig  *string
	CommitlintConfig *string
	// terraform/ and its subfolders, one level deep.
	TerraformFiles []File
	// template-repo-base's commitlint.config.js; nil when that repository wasn't read.
	CanonicalCommitlint *string
	// Nil when the catalogue could not be read, which must not read as "unmanaged".
	InCatalogue *bool
	// Nil when unread or undeclared; an empty slice means declared, requiring nothing.
	RequiredChecks       *[]string
	CodeScanningEnforced *bool
	OpenPRs              []PullRequest
	OpenPRTotal          *int
	Branches             *[]Branch
	BranchTotal          *int
	RenovatePREver       *bool
	LastRelease          *string
	LastReleaseAt        *time.Time
	// The newest few releases, newest first.
	Releases           []Release
	CodeScanningAlerts *[]CodeScanningAlert
	OpenIssues         *[]Issue
	SecretAlerts       *[]SecretScanningAlert
	DependabotAlerts   *[]DependabotAlert
	// Set where the list above is only part of what is open.
	SecretAlertsMore     bool
	DependabotAlertsMore bool
	ActionsSecrets       *[]ActionsSecret
	// The most recently merged pull requests, one page.
	MergedPRs *[]PullRequest
	// Set only on the shared preset's own repository, and only when it was read.
	RenovateFreeze *Freeze
	// One page of runs on the default branch, newest first.
	RunsOnMain *[]WorkflowRun
	// Nil when the shared workflows' latest release is unknown.
	SharedWorkflows *SharedWorkflows
}

// RenovatePRs are the open pull requests Renovate opened.
func (r RepoSnapshot) RenovatePRs() []PullRequest {
	var prs []PullRequest
	for _, pr := range r.OpenPRs {
		if pr.IsRenovate() {
			prs = append(prs, pr)
		}
	}
	return prs
}

// WorkflowNames are the workflow file names, in order.
func (r RepoSnapshot) WorkflowNames() []string {
	names := make([]string, len(r.Workflows))
	for i, w := range r.Workflows {
		names[i] = w.Name
	}
	return names
}

// Finding is one thing worth a human's attention, about one repository.
type Finding struct {
	Repo        string
	Check       string
	Severity    string
	Title       string
	Detail      string
	EvidenceURL string
	// Sent to the triage model in place of Detail where Detail names files.
	PromptDetail *string
	// Days since the underlying fact became true, where there is a timestamp.
	AgeDays *int

	// Filled in by state.Reconcile, not by the checks.
	FirstSeen string
	IsNew     bool
}

// ID is the first twelve hex characters of sha256("repo:check"). Change it and
// every finding reads as new and every suppression stops matching.
func (f Finding) ID() string {
	sum := sha256.Sum256([]byte(f.Repo + ":" + f.Check))
	return hex.EncodeToString(sum[:])[:12]
}

// TriageUsage is one triage call's use. CostUSD is estimated; BalanceUSD is DeepSeek's.
type TriageUsage struct {
	Model            string
	CacheHitTokens   int
	CacheMissTokens  int
	CompletionTokens int
	Peak             bool
	CostUSD          *float64
	BalanceUSD       *string
	LowBalance       bool
}

// PromptTokens is hit plus miss.
func (u TriageUsage) PromptTokens() int { return u.CacheHitTokens + u.CacheMissTokens }

// Suggestion is the model's opinion: never counted, never written to state.
type Suggestion struct {
	Text string
	// Empty for a suggestion about the estate as a whole.
	Repo string
}

// TriageOutcome is everything the triage step produced.
type TriageOutcome struct {
	Findings    []Finding
	Summary     string
	Themes      []string
	Usage       *TriageUsage
	Suggestions []Suggestion
}

// Resolved is a finding a previous run saw that no check produced this time.
type Resolved struct {
	Repo  string
	Title string
}

// Shipped is one repository's releases published in the week before the run, newest first.
// Facts for the reader only: never sent to the model, never written to state.
type Shipped struct {
	Repo     string
	Releases []Release
	// The page was all inside the week, so there may be more.
	More bool
}

// Ignored is a repository skipped by topic, and the topic that matched.
type Ignored struct {
	FullName string
	Topic    string
}

// ScanResult is one run's output, before it becomes an email.
type ScanResult struct {
	Repos    []RepoSnapshot
	Findings []Finding
	ImageTag string
	// Written by the model, and the only two fields here that are.
	Summary         string
	Themes          []string
	Usage           *TriageUsage
	Resolved        []Resolved
	Suggestions     []Suggestion
	Ignored         []Ignored
	SuppressedCount int
	Shipped         []Shipped
}

// Ptr returns a pointer to v, for the optional fields.
func Ptr[T any](v T) *T { return &v }

// AgeDays is whole days between t and Now, floored at zero, or nil without a timestamp.
func AgeDays(t *time.Time) *int {
	if t == nil {
		return nil
	}
	d := FloorDays(Now().Sub(*t))
	if d < 0 {
		d = 0
	}
	return &d
}

// FloorDays is timedelta.days: whole days, rounded towards minus infinity.
func FloorDays(d time.Duration) int {
	day := 24 * time.Hour
	n := int(d / day)
	if d%day < 0 {
		n--
	}
	return n
}
