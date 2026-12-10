// Package checks holds pure functions from one repository to its findings.
// These establish facts; the triage model only reorders and summarises them.
package checks

import "github.com/jay-withers/repo-agent/internal/model"

type Check func(model.RepoSnapshot) []model.Finding

// All is every check in order. Order is the tie-break for findings of equal severity.
var All = []Check{
	DeployFailed,
	// The cause of whatever BlockedPRs finds below it.
	BuildFailed,
	MissingConfig,
	ConfigError,
	OnboardingUnmerged,
	DashboardProblems,
	NeverOpenedAPR,
	// Above StalledPRs: a PR that cannot merge holds back every update it carries.
	SecurityPROpen,
	BlockedPRs,
	StalledPRs,
	TerraformPending,
	DeployPending,
	FailingOnMain,
	DefaultConfigOnly,
	PendingApproval,
	GoneQuiet,
	FreezeInPlace,
	Unmanaged,
	// A required check nothing reports blocks every PR.
	UnreportableRequiredCheck,
	UnenforcedCheck,
	IncompleteTerraformLock,
	NotSharedPreset,
	OpenCodeScanningAlerts,
	OpenSecretScanningAlerts,
	OpenDependabotAlerts,
	OldSecrets,
	PullRequestTargetCheckout,
	UnpinnedActions,
	RetiredRunners,
	OutdatedSharedWorkflows,
	UnscopedToken,
	UnpinnedBaseImage,
	RunsAsRoot,
	NoReadme,
	NoLicense,
	NoDescription,
	NoCI,
	Stale,
	AbandonedPRs,
	StaleBranches,
	StandardDrift,
}

// withoutDetail is the checks that read nothing from the detail query, the only
// ones that can be trusted on a repository it did not answer for.
var withoutDetail = []Check{
	DeployFailed,
	BuildFailed,
	ConfigError,
	DashboardProblems,
	TerraformPending,
	DeployPending,
	PendingApproval,
	FreezeInPlace,
	Unmanaged,
	OpenCodeScanningAlerts,
	OpenSecretScanningAlerts,
	OpenDependabotAlerts,
	OldSecrets,
	NoLicense,
	NoDescription,
	Stale,
}

// RunAll skips archived repositories: every finding would be true and unactionable.
func RunAll(s model.RepoSnapshot) []model.Finding {
	if s.Archived {
		return nil
	}
	run := All
	if s.DetailUnread {
		run = withoutDetail
	}
	var out []model.Finding
	for _, check := range run {
		out = append(out, check(s)...)
	}
	return out
}

func finding(s model.RepoSnapshot, check, severity, title, detail, url string, age *int) []model.Finding {
	return []model.Finding{{
		Repo: s.FullName, Check: check, Severity: severity,
		Title: title, Detail: detail, EvidenceURL: url, AgeDays: age,
	}}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// pyStr is Python's f"{x}" of an optional string: None prints as "None".
func pyStr(p *string) string {
	if p == nil {
		return "None"
	}
	return *p
}
