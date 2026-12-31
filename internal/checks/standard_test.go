package checks

// Cases mirror factory's scripts/tests/test_standard_check.py, so the two agree.

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jay-withers/repo-agent/internal/model"
)

const stdSHA = "f748462468ce1fc5b385413fba07e41afc28c1db"

var (
	stdCommitlint = "module.exports = { extends: [\"@commitlint/config-conventional\"] };\n"
	stdMakefile   = ".DEFAULT_GOAL := help\n\nhelp: ## Help\n\t@true\ninstall:\n\t@true\nlint:\n\t@true\n"
	stdPreCommit  = func() string {
		text := "repos:\n  - repo: https://example.invalid/hooks\n    rev: " + stdSHA + " # v1.0.0\n    hooks:\n"
		for _, h := range baseHooks {
			text += "      - id: " + h + "\n"
		}
		return text
	}()
	stdCI = `name: ci-pre-commit

on:
  pull_request:

permissions:
  contents: read

jobs:
  pre-commit:
    uses: jay-withers/workflows/.github/workflows/pre-commit.yml@` + stdSHA + ` # v1.39.0
  extra:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    steps:
      - uses: actions/checkout@` + stdSHA + ` # v6.0.1
      - run: true
`
	stdGit = "git::https://github.com/Azure/terraform-azurerm-avm-res-x.git?ref=" + stdSHA
)

// cleanRepo meets every ported rule.
func cleanRepo() model.RepoSnapshot {
	s := snap()
	s.Name, s.FullName = "alpha", "o/alpha"
	s.Makefile = model.Ptr(stdMakefile)
	s.PreCommitConfig = model.Ptr(stdPreCommit)
	s.CommitlintConfig = model.Ptr(stdCommitlint)
	s.CanonicalCommitlint = model.Ptr(stdCommitlint)
	s.RenovateJSON = model.Ptr(`{"extends": ["github>jay-withers/renovate"]}` + "\n")
	s.Workflows = []model.Workflow{{Name: "ci-pre-commit.yml", Text: stdCI}}
	return s
}

func ruleIDs(found []drift) []string {
	var ids []string
	for _, d := range found {
		if !slices.Contains(ids, d.rule) {
			ids = append(ids, d.rule)
		}
	}
	slices.Sort(ids)
	return ids
}

func wantRules(t *testing.T, found []drift, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := ruleIDs(found); !slices.Equal(got, want) {
		t.Errorf("rules %v, want %v (%v)", got, want, found)
	}
}

func TestStandardACleanRepoHasNoDrift(t *testing.T) {
	wantRules(t, standardDrift(cleanRepo()))
	if got := StandardDrift(cleanRepo()); got != nil {
		t.Errorf("got %v", got)
	}
}

func TestStandardMakefileWithoutDefaultGoalOrInstall(t *testing.T) {
	s := cleanRepo()
	s.Makefile = model.Ptr("help:\n\t@true\nlint:\n\t@true\n")
	found := standardDrift(s)
	wantRules(t, found, "makefile-targets", "makefile-default")
	if found[0].reason != "no install target" ||
		found[1].reason != "`make` alone doesn't print help (.DEFAULT_GOAL := help)" {
		t.Errorf("reasons %v", found)
	}
}

func TestStandardMakeAssignmentIsNotATarget(t *testing.T) {
	targets := makeTargets("install := yes\nPORT ?= 1\nlint::\n")
	if targets["install"] || targets["PORT"] || !targets["lint"] {
		t.Errorf("targets %v", targets)
	}
}

func TestStandardPreCommitRevByTag(t *testing.T) {
	s := cleanRepo()
	s.PreCommitConfig = model.Ptr(strings.Replace(stdPreCommit, stdSHA+" # v1.0.0", "v1.0.0", 1))
	found := standardDrift(s)
	wantRules(t, found, "pre-commit-pin")
	if found[0].reason != "line 3: rev v1.0.0 is not a SHA with its tag as a comment" {
		t.Errorf("reason %q", found[0].reason)
	}
}

func TestStandardPreCommitSHAWithoutTagComment(t *testing.T) {
	s := cleanRepo()
	s.PreCommitConfig = model.Ptr(strings.Replace(stdPreCommit, " # v1.0.0", "", 1))
	wantRules(t, standardDrift(s), "pre-commit-pin")
}

func TestStandardPreCommitMissingHook(t *testing.T) {
	s := cleanRepo()
	s.PreCommitConfig = model.Ptr(strings.Replace(stdPreCommit, "      - id: gitleaks\n", "", 1))
	if got := standardDrift(s); len(got) != 1 || got[0] != (drift{"pre-commit-hooks", "missing gitleaks"}) {
		t.Errorf("got %v", got)
	}
}

func TestStandardRenovateExtends(t *testing.T) {
	s := cleanRepo()
	s.RenovateJSON = model.Ptr(`{"extends": ["config:recommended"], "regexManagers": []}`)
	found := standardDrift(s)
	wantRules(t, found, "renovate-extends")
	if found[0].reason != "doesn't extend github>jay-withers/renovate" {
		t.Errorf("reason %q", found[0].reason)
	}
	s.RenovateJSON = model.Ptr(`{}`)
	wantRules(t, standardDrift(s), "renovate-extends")
}

func TestStandardRenovateReadsOnlyRenovateJSONThatParses(t *testing.T) {
	s := cleanRepo()
	s.RenovateJSON = nil
	s.RenovateConfig = model.Ptr(`{"extends": ["config:recommended"]}`)
	s.RenovateConfigPath = model.Ptr(".github/renovate.json5")
	wantRules(t, standardDrift(s))
	s.RenovateJSON = model.Ptr(`{"extends": [`)
	wantRules(t, standardDrift(s))
}

func TestStandardCommitlintFormattingAndESMAreTheSameFile(t *testing.T) {
	for _, text := range []string{
		"module.exports = {\n  extends: ['@commitlint/config-conventional'],\n};\n",
		"// ESM: package.json says \"type\": \"module\"\nexport default { extends: [\"@commitlint/config-conventional\"] };\n",
	} {
		s := cleanRepo()
		s.CommitlintConfig = model.Ptr(text)
		wantRules(t, standardDrift(s))
	}
}

func TestStandardCommitlintURLIsNotAComment(t *testing.T) {
	base := "module.exports = { extends: [\"@commitlint/config-conventional\"], helpUrl: \"https://x/a\" };\n"
	s := cleanRepo()
	s.CanonicalCommitlint = model.Ptr(base)
	s.CommitlintConfig = model.Ptr(strings.Replace(base, "x/a", "x/b", 1))
	found := standardDrift(s)
	wantRules(t, found, "commitlint")
	if found[0].reason != "commitlint.config.js isn't template-repo-base's (an ES module form is fine)" {
		t.Errorf("reason %q", found[0].reason)
	}
}

func TestStandardCommitlintWithOtherRules(t *testing.T) {
	s := cleanRepo()
	s.CommitlintConfig = model.Ptr("module.exports = { extends: [\"@commitlint/config-conventional\"], rules: {} };\n")
	wantRules(t, standardDrift(s), "commitlint")
}

func TestStandardCommitlintIsSilentWithoutTheTemplatesFile(t *testing.T) {
	s := cleanRepo()
	s.CommitlintConfig = model.Ptr("module.exports = { rules: {} };\n")
	s.CanonicalCommitlint = nil
	wantRules(t, standardDrift(s))
}

func workflowRepo(name, text string) model.RepoSnapshot {
	s := cleanRepo()
	s.Workflows = []model.Workflow{{Name: name, Text: text}}
	return s
}

func TestStandardSharedTerraformDeployNeedsConcurrency(t *testing.T) {
	text := "on:\n  workflow_call:\n\njobs:\n  deploy:\n    runs-on: x\n    timeout-minutes: 5\n    steps:\n      - run: true\n"
	found := standardDrift(workflowRepo("terraform-deploy.yml", text))
	wantRules(t, found, "workflow-concurrency")
	if found[0].reason != "terraform-deploy.yml: no concurrency: around the state lock" {
		t.Errorf("reason %q", found[0].reason)
	}
	withJob := strings.Replace(text, "    runs-on: x\n", "    runs-on: x\n    concurrency:\n      group: g\n", 1)
	wantRules(t, standardDrift(workflowRepo("terraform-deploy.yml", withJob)))
	withTop := strings.Replace(text, "jobs:\n", "concurrency: g\njobs:\n", 1)
	wantRules(t, standardDrift(workflowRepo("terraform-deploy.yml", withTop)))
	// A caller of the shared workflow, not the shared workflow itself.
	wantRules(t, standardDrift(workflowRepo("terraform-deploy.yml", strings.Replace(text, "workflow_call", "push", 1))))
}

func TestStandardStepsJobNeedsTimeoutButACallerJobCantHaveOne(t *testing.T) {
	found := standardDrift(workflowRepo("ci-pre-commit.yml", strings.Replace(stdCI, "    timeout-minutes: 5\n", "", 1)))
	if len(found) != 1 || found[0] != (drift{"workflow-timeout", "ci-pre-commit.yml: job extra runs steps with no timeout-minutes"}) {
		t.Errorf("got %v", found)
	}
}

func TestStandardFourSpaceWorkflow(t *testing.T) {
	text := "on:\n    pull_request:\npermissions: {}\njobs:\n    extra:\n        runs-on: x\n        steps:\n            - run: true\n"
	wantRules(t, standardDrift(workflowRepo("ci-pre-commit.yml", text)), "workflow-timeout")
}

func TestStandardWorkflowTriggers(t *testing.T) {
	cases := map[string][]string{
		"on: [push, pull_request]\n":                     {"pull_request", "push"},
		"\"on\": workflow_call # shared\n":               {"workflow_call"},
		"on:\n  workflow_call:\n    inputs: {}\njobs:\n": {"workflow_call"},
		"on:\n    push:\n":                               nil,
		"name: x\n":                                      nil,
	}
	for text, want := range cases {
		if got := slices.Sorted(mapKeys(workflowTriggers(text))); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func mapKeys(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func tfRepo(files ...model.File) model.RepoSnapshot {
	s := cleanRepo()
	s.TerraformFiles = files
	return s
}

func tfModule(sourceLine string) string {
	return "resource \"x\" \"y\" {\n  source = \"not-a-module\"\n}\n\nmodule \"m\" {\n  " + sourceLine + "\n  name = \"x\"\n}\n"
}

func TestStandardRegistrySourceIsReportedWithFileAndLine(t *testing.T) {
	found := standardDrift(tfRepo(model.File{Path: "terraform/main.tf", Text: tfModule("source  = \"Azure/naming/azurerm\"\n  version = \"~> 0.4\"")}))
	want := []drift{{"tf-module-pin", "terraform/main.tf:6: module source Azure/naming/azurerm is not git::https://github.com/<owner>/<repo>"}}
	if !slices.Equal(found, want) {
		t.Errorf("got %v", found)
	}
}

func TestStandardGitSourcePinnedWithTagAndLocalSourcesAreFine(t *testing.T) {
	found := standardDrift(tfRepo(
		model.File{Path: "terraform/main.tf", Text: tfModule("source = \"" + stdGit + "\" # v0.4.1")},
		model.File{Path: "terraform/sub.tf", Text: tfModule("source = \"" + strings.Replace(stdGit, ".git?", ".git//modules/sub?", 1) + "\" #v1.0.0")},
		model.File{Path: "terraform/local.tf", Text: "module \"a\" {\n  source = \"./modules/a\"\n}\nmodule \"b\" { source = \"../b\" }\n"},
	))
	wantRules(t, found)
}

func TestStandardGitSourceByTagOrWithoutComment(t *testing.T) {
	found := standardDrift(tfRepo(
		model.File{Path: "terraform/main.tf", Text: tfModule("source = \"" + stdGit[:len(stdGit)-40] + "v0.4.1\"")},
		model.File{Path: "terraform/sub.tf", Text: tfModule("source = \"" + stdGit + "\"")},
	))
	wantRules(t, found, "tf-module-pin")
	if len(found) != 2 {
		t.Errorf("got %v", found)
	}
}

func TestStandardOnlyTheFormRenovateMoves(t *testing.T) {
	cases := map[string][2]string{
		"another host":          {"source = \"" + strings.Replace(stdGit, "github.com", "gitlab.com", 1) + "\" # v1.0.0", "is not git::https://github.com/<owner>/<repo>"},
		"extra query":           {"source = \"" + strings.Replace(stdGit, "?ref=", "?depth=1&ref=", 1) + "\" # v1.0.0", "is not pinned by ?ref=<40-hex SHA> alone"},
		"upper-case SHA":        {"source = \"" + strings.Replace(strings.ToUpper(stdGit), "GIT::HTTPS://GITHUB.COM", "git::https://github.com", 1) + "\" # v1.0.0", "is not pinned by ?ref=<40-hex SHA> alone"},
		"comment not a version": {"source = \"" + stdGit + "\" # pinned", "has no `# <version>` comment on its line"},
	}
	for name, c := range cases {
		found := standardDrift(tfRepo(model.File{Path: "terraform/main.tf", Text: tfModule(c[0])}))
		if len(found) != 1 || !strings.HasSuffix(found[0].reason, c[1]) {
			t.Errorf("%s: %v", name, found)
		}
	}
}

func TestStandardGitSourceWithAVersionArgument(t *testing.T) {
	found := standardDrift(tfRepo(model.File{Path: "terraform/main.tf", Text: tfModule("source  = \"" + stdGit + "\" # v0.4.1\n  version = \"0.4.1\"")}))
	want := []drift{{"tf-module-pin", "terraform/main.tf:7: a git module source takes no version argument"}}
	if !slices.Equal(found, want) {
		t.Errorf("got %v", found)
	}
}

func TestStandardCheckovSkipOfCKVTF1(t *testing.T) {
	body := "source = \"" + stdGit + "\" # v0.4.1"
	found := standardDrift(tfRepo(
		model.File{Path: "terraform/sub.tf", Text: tfModule("#checkov:skip=CKV_TF_1:why\n  " + body)},
		model.File{Path: "terraform/main.tf", Text: tfModule("# checkov:skip=CKV_TF_1: pinned by semver\n  " + body)},
	))
	want := []drift{
		{"tf-module-pin", "terraform/main.tf:6: checkov:skip=CKV_TF_1 turns off the module pin check"},
		{"tf-module-pin", "terraform/sub.tf:6: checkov:skip=CKV_TF_1 turns off the module pin check"},
	}
	if !slices.Equal(found, want) {
		t.Errorf("got %v", found)
	}
}

func TestStandardOtherCheckovSkipsAndNonTerraformFilesAreIgnored(t *testing.T) {
	found := standardDrift(tfRepo(
		model.File{Path: "terraform/main.tf", Text: tfModule("# checkov:skip=CKV_TF_2: no\n  source = \"./m\"")},
		model.File{Path: "terraform/README.md", Text: tfModule("source = \"Azure/naming/azurerm\"")},
	))
	wantRules(t, found)
}

func TestStandardModuleFilesAreReadRootFirstThenEachComponent(t *testing.T) {
	registry := tfModule("source = \"Azure/naming/azurerm\"")
	found := standardDrift(tfRepo(
		model.File{Path: "terraform/b/main.tf", Text: registry},
		model.File{Path: "terraform/z.tf", Text: registry},
		model.File{Path: "terraform/a/main.tf", Text: registry},
	))
	var files []string
	for _, d := range found {
		files = append(files, strings.SplitN(d.reason, ":", 2)[0])
	}
	if !slices.Equal(files, []string{"terraform/z.tf", "terraform/a/main.tf", "terraform/b/main.tf"}) {
		t.Errorf("order %v", files)
	}
}

func TestStandardExceptionExcusesOnlyItsRule(t *testing.T) {
	s := cleanRepo()
	s.Name, s.FullName = "renovate", "jay-withers/renovate"
	s.RenovateJSON = model.Ptr(`{"extends": ["local>jay-withers/renovate"]}`)
	s.Makefile = model.Ptr("help:\n\t@true\ninstall:\n\t@true\nlint:\n\t@true\n")
	got := StandardDrift(s)
	if len(got) != 1 || strings.Contains(got[0].Detail, "renovate-extends") || !strings.Contains(got[0].Detail, "makefile-default") {
		t.Errorf("got %v", got)
	}
}

func TestStandardSkippedReposAreLeftOutWhole(t *testing.T) {
	for _, name := range []string{"git-demo", "terraform-root-aks", "market-agent"} {
		s := cleanRepo()
		s.Name = name
		s.Makefile = model.Ptr("")
		s.PreCommitConfig = model.Ptr("rev: v1\n")
		if got := StandardDrift(s); got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	if _, ok := standardSkip["template-repo-base"]; ok {
		t.Error("factory checks the templates too")
	}
}

func TestStandardExemptionTableMirrorsFactory(t *testing.T) {
	want := map[string]map[string]bool{
		"toolchain":         {"files:mise.toml": true, "files:mise.lock": true},
		"renovate":          {"renovate-extends": true},
		"azure-landingzone": {"tf-standards-script": true},
		"aws-landingzone":   {"tf-required-version": true, "tf-provider-version": true},
		"repo-agent":        {"tf-required-version": true, "tf-provider-version": true},
	}
	for repo, rules := range want {
		for rule := range rules {
			if standardExceptions[repo][rule] == "" {
				t.Errorf("%s is excused from %s in factory", repo, rule)
			}
		}
		if len(standardExceptions[repo]) != len(rules) {
			t.Errorf("%s: %v", repo, standardExceptions[repo])
		}
	}
	if len(standardExceptions) != len(want) || len(standardSkip) != 3 {
		t.Errorf("skip %v, exceptions %v", standardSkip, standardExceptions)
	}
}

func TestStandardNilFilesAreSilent(t *testing.T) {
	s := snap()
	s.Workflows = nil
	if got := StandardDrift(s); got != nil {
		t.Errorf("got %v", got)
	}
}

func TestStandardDriftIsOneLowFindingNamingEachRuleCapped(t *testing.T) {
	s := cleanRepo()
	pre := "repos:\n"
	for i := range 12 {
		pre += fmt.Sprintf("  - repo: r%d\n    rev: v%d\n", i, i)
	}
	s.PreCommitConfig = model.Ptr(pre)
	got := StandardDrift(s)
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	f := got[0]
	if f.Check != "standard.drift" || f.Severity != "low" || f.Repo != "o/alpha" ||
		f.Title != "13 repo-standard rule break(s): pre-commit-pin, pre-commit-hooks" {
		t.Errorf("finding %+v", f)
	}
	if !strings.HasPrefix(f.Detail, "pre-commit-pin: line 3: rev v0 is not a SHA with its tag as a comment; ") ||
		!strings.Contains(f.Detail, "; and 3 more.") || strings.Contains(f.Detail, "line 23:") ||
		!strings.Contains(f.Detail, "standard-check") {
		t.Errorf("detail %q", f.Detail)
	}
}

func TestStandardRenovateExtendsReadsAsPythonsIn(t *testing.T) {
	cases := map[string]bool{
		`{"extends": "github>jay-withers/renovate#v1"}`: false,
		`{"extends": "config:recommended"}`:             true,
		`{"extends": {"a": 1}}`:                         true,
		`{"extends": 3}`:                                false,
		`[]`:                                            false,
	}
	for text, broken := range cases {
		if got := len(checkRenovateExtends(text)) == 1; got != broken {
			t.Errorf("%s: broken %v", text, got)
		}
	}
}

func TestStandardCommitlintWithoutAModuleFormIsComparedWhole(t *testing.T) {
	if commitlintBody("{ a: 'b', }\n") != `{a:"b"}` {
		t.Error(commitlintBody("{ a: 'b', }\n"))
	}
}

func TestStandardRepeatedJobKeepsItsPlaceAndAnUnclosedModuleIsReadToTheEnd(t *testing.T) {
	jobs := workflowJobs("jobs:\n  a:\n    steps: []\n  b:\n    steps: []\n  a:\n    runs-on: x\n")
	if len(jobs) != 2 || jobs[0].name != "a" || jobs[0].keys["steps"] || !jobs[1].keys["steps"] {
		t.Errorf("jobs %+v", jobs)
	}
	found := standardDrift(tfRepo(
		model.File{Path: "terraform/main.tf", Text: "module \"x\" {\n  name = \"y\"\n}\nmodule \"z\" {\n  source = \"Azure/naming/azurerm\"\n"},
	))
	if len(found) != 1 || !strings.HasPrefix(found[0].reason, "terraform/main.tf:5: ") {
		t.Errorf("got %v", found)
	}
}

func TestStandardDriftSendsTheModelOnlyRuleIDsAndCounts(t *testing.T) {
	s := tfRepo(model.File{Path: "terraform/main.tf", Text: tfModule("source = \"Azure/naming/azurerm\"")})
	s.Workflows = []model.Workflow{{Name: "ci-secret-name.yml", Text: strings.Replace(stdCI, "    timeout-minutes: 5\n", "", 1)}}
	f := StandardDrift(s)[0]
	if f.PromptDetail == nil || *f.PromptDetail != "workflow-timeout (1), tf-module-pin (1). factory's `make standard-check` lists them." {
		t.Errorf("prompt detail %v", f.PromptDetail)
	}
	if !strings.Contains(f.Detail, "terraform/main.tf:6") {
		t.Error("the email keeps the full detail")
	}
}

func TestStandardModuleSourceIsQuotedWithoutCredentialsOrQuery(t *testing.T) {
	cases := map[string]string{
		"git::https://user:tok@gitlab.com/o/r.git?ref=v1": "git::https://gitlab.com/o/r.git",
		"https://tok@example.com/m.zip?sig=abc":           "https://example.com/m.zip",
		"git@github.com:o/r.git?ref=v1":                   "github.com:o/r.git",
		"Azure/naming/azurerm":                            "Azure/naming/azurerm",
	}
	for source, want := range cases {
		found := standardDrift(tfRepo(model.File{Path: "terraform/main.tf", Text: tfModule("source = \"" + source + "\"")}))
		if len(found) != 1 || !strings.Contains(found[0].reason, "module source "+want+" is not") {
			t.Errorf("%s: %v", source, found)
		}
	}
}

func TestStandardRenovateExtendsReadsTheWholeRootRenovateJSON(t *testing.T) {
	s := cleanRepo()
	whole := `{"description": "` + strings.Repeat("x", 9000) + `", "extends": ["github>jay-withers/renovate"]}`
	s.RenovateConfig = model.Ptr(whole[:8000] + "\n… [truncated]")
	s.RenovateJSON = model.Ptr(whole)
	wantRules(t, standardDrift(s))
	s.RenovateJSON = model.Ptr(`{"extends": ["config:recommended"]}`)
	s.RenovateConfigPath = model.Ptr(".github/renovate.json5")
	wantRules(t, standardDrift(s), "renovate-extends")
}
