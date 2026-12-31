package checks

// A port of part of jay-withers/factory's scripts/standard-check.py, the source
// of truth for docs/repo-standard.md: each rule keeps that script's logic and
// wording so the two agree. Change both together.

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
)

// standardSkip is factory's SKIP: repos left out whole.
var standardSkip = map[string]string{
	"git-demo":           "the deliberate exception to all of it (Every repo)",
	"terraform-root-aks": "parked (Known drift)",
	"market-agent":       "paused (Known drift)",
}

// standardExceptions is factory's EXCEPTIONS, verbatim, including rules not ported here.
var standardExceptions = map[string]map[string]string{
	"toolchain": {
		"files:mise.toml": "it installs mise (Every repo)",
		"files:mise.lock": "it installs mise (Every repo)",
	},
	"renovate": {
		"renovate-extends": "it is the preset, so it extends itself as local> (Every repo)",
	},
	"azure-landingzone": {
		"tf-standards-script": "one directory per component (Roots that differ on purpose)",
	},
	"aws-landingzone": {
		"tf-required-version": "S3 state locking needs 1.11 (Terraform repos)",
		"tf-provider-version": "pinned exactly for the HashiCorp freeze (Terraform repos)",
	},
	"repo-agent": {
		"tf-required-version": "S3 state locking needs 1.11 (Terraform repos)",
		"tf-provider-version": "pinned exactly for the HashiCorp freeze (Terraform repos)",
	},
}

var (
	baseHooks = []string{
		"trailing-whitespace", "end-of-file-fixer", "mixed-line-ending", "check-yaml",
		"check-merge-conflict", "check-case-conflict", "check-symlinks",
		"check-added-large-files", "forbid-new-submodules",
		"check-shebang-scripts-are-executable", "gitleaks", "actionlint",
		"shellcheck", "commitlint", "no-commit-to-branch",
	}
	makeTargetsWanted = []string{"help", "install", "lint"}
	// Shared workflows that take a Terraform state lock.
	lockingWorkflows = map[string]bool{"terraform-deploy.yml": true}

	revRe            = regexp.MustCompile(`^\s*rev:\s*['"]?([^\s'"#]+)['"]?\s*(#\s*\S+)?`)
	hookIDRe         = regexp.MustCompile(`^\s*-\s*id:\s*([\w.-]+)`)
	makeTargetRe     = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:`)
	defaultGoalRe    = regexp.MustCompile(`(?m)^\.DEFAULT_GOAL\s*:?=\s*help\s*$`)
	jsCommentRe      = regexp.MustCompile(`(?m)^\s*//[^\n]*`)
	whitespaceRe     = regexp.MustCompile(`\s+`)
	topKeyRe         = regexp.MustCompile(`^([A-Za-z_][\w-]*):`)
	keyRe            = regexp.MustCompile(`^( +)([A-Za-z_][\w-]*):`)
	triggerRe        = regexp.MustCompile(`^(?:on|"on"|'on'):\s*(.*)$`)
	triggerEventRe   = regexp.MustCompile(`^  ([\w-]+):`)
	wordRe           = regexp.MustCompile(`[\w-]+`)
	moduleRe         = regexp.MustCompile(`(?m)^\s*module\s+"[^"]*"\s*\{`)
	moduleSourceRe   = regexp.MustCompile(`(?m)^[ \t]*source[ \t]*=[ \t]*"([^"]*)"(.*)$`)
	moduleVersionRe  = regexp.MustCompile(`(?m)^[ \t]*version[ \t]*=`)
	gitSHASourceRe   = regexp.MustCompile(`^git::https://github\.com/[^/"?]+/[^/"?]+?(\.git)?(//[^?"]*)?\?ref=[0-9a-f]{40}$`)
	versionCommentRe = regexp.MustCompile(`^[ \t]*#[ \t]*v?[0-9]`)
	ckvTF1SkipRe     = regexp.MustCompile(`#\s*checkov:skip=CKV_TF_1\b`)
)

// githubSource is the form jay-withers/renovate's custom manager reads; any other SHA pin is never moved.
const githubSource = "git::https://github.com/"

type drift struct{ rule, reason string }

// StandardDrift: rules of factory's docs/repo-standard.md this repository breaks.
func StandardDrift(s model.RepoSnapshot) []model.Finding {
	found := standardDrift(s)
	if len(found) == 0 {
		return nil
	}
	var rules, named, counted []string
	count := map[string]int{}
	for _, d := range found {
		if count[d.rule] == 0 {
			rules = append(rules, d.rule)
		}
		count[d.rule]++
	}
	for _, r := range rules {
		counted = append(counted, fmt.Sprintf("%s (%d)", r, count[r]))
	}
	for _, d := range found[:min(maxNamed, len(found))] {
		named = append(named, d.rule+": "+d.reason)
	}
	more := ""
	if n := len(found) - maxNamed; n > 0 {
		more = fmt.Sprintf("; and %d more", n)
	}
	f := finding(s, "standard.drift", "low",
		fmt.Sprintf("%d repo-standard rule break(s): %s", len(found), strings.Join(rules, ", ")),
		strings.Join(named, "; ")+more+". factory's `make standard-check` lists every one, "+
			"and its docs/repo-standard.md says what each rule asks for.",
		s.URL, nil)
	// The detail names files, jobs and module sources, which never go to the model.
	f[0].PromptDetail = model.Ptr(strings.Join(counted, ", ") + ". factory's `make standard-check` lists them.")
	return f
}

// standardDrift is factory's check_repo, for the rules ported, in its order.
func standardDrift(s model.RepoSnapshot) []drift {
	if _, skip := standardSkip[s.Name]; skip {
		return nil
	}
	var found []drift
	found = append(found, checkMakefile(deref(s.Makefile))...)
	found = append(found, checkPreCommit(deref(s.PreCommitConfig))...)
	found = append(found, checkRenovateExtends(deref(s.RenovateJSON))...)
	found = append(found, checkCommitlint(deref(s.CommitlintConfig), s.CanonicalCommitlint)...)
	found = append(found, checkWorkflows(s.Workflows)...)
	found = append(found, checkModulePins(s.TerraformFiles)...)
	excused := standardExceptions[s.Name]
	return slices.DeleteFunc(found, func(d drift) bool { return excused[d.rule] != "" })
}

// makeTargets: `name:` but not `name :=`.
func makeTargets(text string) map[string]bool {
	targets := map[string]bool{}
	for _, line := range pyfmt.SplitLines(text) {
		if m := makeTargetRe.FindStringSubmatchIndex(line); m != nil && !strings.HasPrefix(line[m[1]:], "=") {
			targets[line[m[2]:m[3]]] = true
		}
	}
	return targets
}

func checkMakefile(text string) []drift {
	if text == "" {
		return nil
	}
	var found []drift
	targets := makeTargets(text)
	var missing []string
	for _, t := range makeTargetsWanted {
		if !targets[t] {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		found = append(found, drift{"makefile-targets", "no " + strings.Join(missing, ", ") + " target"})
	}
	if !defaultGoalRe.MatchString(text) {
		found = append(found, drift{"makefile-default", "`make` alone doesn't print help (.DEFAULT_GOAL := help)"})
	}
	return found
}

func checkPreCommit(text string) []drift {
	if text == "" {
		return nil
	}
	var found []drift
	hooks := map[string]bool{}
	for n, line := range pyfmt.SplitLines(text) {
		if m := revRe.FindStringSubmatch(line); m != nil && (!shaRe.MatchString(m[1]) || m[2] == "") {
			found = append(found, drift{"pre-commit-pin", fmt.Sprintf("line %d: rev %s is not a SHA with its tag as a comment", n+1, m[1])})
		}
		if m := hookIDRe.FindStringSubmatch(line); m != nil {
			hooks[m[1]] = true
		}
	}
	var missing []string
	for _, h := range baseHooks {
		if !hooks[h] {
			missing = append(missing, h)
		}
	}
	if len(missing) > 0 {
		found = append(found, drift{"pre-commit-hooks", "missing " + strings.Join(missing, ", ")})
	}
	return found
}

// checkRenovateExtends stays silent on a config that doesn't parse: renovate.config_error says so.
func checkRenovateExtends(text string) []drift {
	var config map[string]any
	if text == "" || json.Unmarshal([]byte(text), &config) != nil {
		return nil
	}
	const preset = "github>jay-withers/renovate"
	// Python's `in`, which factory uses: an element, a substring or a key. Any
	// other type raises there, so it is silent here.
	found := false
	switch extends := config["extends"].(type) {
	case nil:
	case []any:
		found = slices.Contains(extends, any(preset))
	case string:
		found = strings.Contains(extends, preset)
	case map[string]any:
		_, found = extends[preset]
	default:
		return nil
	}
	if found {
		return nil
	}
	return []drift{{"renovate-extends", "doesn't extend github>jay-withers/renovate"}}
}

// commitlintBody is the config with comments, whitespace, quote style and module form dropped.
func commitlintBody(text string) string {
	text = jsCommentRe.ReplaceAllString(text, "")
	text = strings.TrimRight(strings.ReplaceAll(whitespaceRe.ReplaceAllString(text, ""), "'", `"`), ";")
	text = strings.ReplaceAll(strings.ReplaceAll(text, ",}", "}"), ",]", "]")
	for _, prefix := range []string{"module.exports=", "exportdefault"} {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			return rest
		}
	}
	return text
}

func checkCommitlint(text string, canonical *string) []drift {
	if text == "" || canonical == nil {
		return nil
	}
	if commitlintBody(text) != commitlintBody(*canonical) {
		return []drift{{"commitlint", "commitlint.config.js isn't template-repo-base's (an ES module form is fine)"}}
	}
	return nil
}

// workflowJob is one job's own keys, in the order the file declares the jobs.
type workflowJob struct {
	name string
	keys map[string]bool
}

// workflowJobs reads the block-style YAML every repo uses, at whatever indent the file uses.
func workflowJobs(text string) []workflowJob {
	var jobs []workflowJob
	inJobs, current := false, -1
	jobIndent, keyIndent := -1, -1
	for _, line := range pyfmt.SplitLines(text) {
		if m := topKeyRe.FindStringSubmatch(line); m != nil {
			inJobs, current = m[1] == "jobs", -1
			continue
		}
		m := keyRe.FindStringSubmatch(line)
		if !inJobs || m == nil {
			continue
		}
		indent, key := len(m[1]), m[2]
		if jobIndent < 0 {
			jobIndent = indent
		}
		switch {
		case indent == jobIndent:
			// A repeated key replaces the job but keeps its place, as a dict does.
			current = slices.IndexFunc(jobs, func(j workflowJob) bool { return j.name == key })
			if current < 0 {
				jobs = append(jobs, workflowJob{name: key})
				current = len(jobs) - 1
			}
			jobs[current].keys = map[string]bool{}
		case current >= 0 && indent > jobIndent:
			if keyIndent < 0 {
				keyIndent = indent
			}
			if indent == keyIndent {
				jobs[current].keys[key] = true
			}
		}
	}
	return jobs
}

// workflowTriggers is the event names under `on:` (block form, or the inline list/scalar).
func workflowTriggers(text string) map[string]bool {
	lines := pyfmt.SplitLines(text)
	for i, line := range lines {
		m := triggerRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		events := map[string]bool{}
		inline, _, _ := strings.Cut(m[1], "#")
		if inline = strings.TrimSpace(inline); inline != "" {
			for _, w := range wordRe.FindAllString(inline, -1) {
				events[w] = true
			}
			return events
		}
		for _, sub := range lines[i+1:] {
			if topKeyRe.MatchString(sub) {
				break
			}
			if ev := triggerEventRe.FindStringSubmatch(sub); ev != nil {
				events[ev[1]] = true
			}
		}
		return events
	}
	return map[string]bool{}
}

func isReusableOnly(text string) bool {
	triggers := workflowTriggers(text)
	return len(triggers) == 1 && triggers["workflow_call"]
}

// checkWorkflows is check_workflows' workflow-concurrency and workflow-timeout.
func checkWorkflows(workflows []model.Workflow) []drift {
	sorted := slices.Clone(workflows)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var found []drift
	for _, w := range sorted {
		jobs := workflowJobs(w.Text)
		// Applies, plans and drift checks of one state queue, never overlap.
		if lockingWorkflows[w.Name] && isReusableOnly(w.Text) && !hasTopKey(w.Text, "concurrency") &&
			!slices.ContainsFunc(jobs, func(j workflowJob) bool { return j.keys["concurrency"] }) {
			found = append(found, drift{"workflow-concurrency", w.Name + ": no concurrency: around the state lock"})
		}
		for _, job := range jobs {
			if job.keys["steps"] && !job.keys["timeout-minutes"] {
				found = append(found, drift{"workflow-timeout", fmt.Sprintf("%s: job %s runs steps with no timeout-minutes", w.Name, job.name)})
			}
		}
	}
	return found
}

func hasTopKey(text, key string) bool {
	for _, line := range pyfmt.SplitLines(text) {
		if m := topKeyRe.FindStringSubmatch(line); m != nil && m[1] == key {
			return true
		}
	}
	return false
}

// moduleSourceProblem is why a module source isn't one Renovate can move, or "".
func moduleSourceProblem(source, restOfLine string) string {
	switch {
	case !strings.HasPrefix(source, githubSource):
		return "is not git::https://github.com/<owner>/<repo>"
	case !gitSHASourceRe.MatchString(source):
		return "is not pinned by ?ref=<40-hex SHA> alone"
	case !versionCommentRe.MatchString(restOfLine):
		return "has no `# <version>` comment on its line"
	}
	return ""
}

// quotedSource drops a source's userinfo and query, which can carry credentials,
// before it is quoted in an email.
func quotedSource(source string) string {
	source, _, _ = strings.Cut(source, "?")
	scheme, rest, found := strings.Cut(source, "://")
	if !found {
		scheme, rest = "", source
	} else {
		scheme += "://"
	}
	host, _, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(host, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	return scheme + rest
}

// bracedFrom is the body of the block whose `{` ends just before start.
func bracedFrom(text string, start int) string {
	depth := 1
	for i := start; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
		}
		if depth == 0 {
			return text[start:i]
		}
	}
	return text[start:]
}

func lineOf(text string, pos int) int { return strings.Count(text[:pos], "\n") + 1 }

// checkModulePins: every non-local module from git at a SHA, its tag as a comment, and no CKV_TF_1 skip.
func checkModulePins(files []model.File) []drift {
	// os.walk's order: a directory's own files, then each subdirectory's.
	sorted := slices.Clone(files)
	sort.SliceStable(sorted, func(i, j int) bool {
		di, dj := path.Dir(sorted[i].Path), path.Dir(sorted[j].Path)
		if di != dj {
			return di < dj
		}
		return sorted[i].Path < sorted[j].Path
	})
	var found []drift
	for _, f := range sorted {
		if path.Ext(f.Path) != ".tf" || path.Base(f.Path) == ".tf" {
			continue
		}
		type at struct {
			line int
			why  string
		}
		var here []at
		text := f.Text
		for _, m := range moduleRe.FindAllStringIndex(text, -1) {
			start := m[1]
			body := bracedFrom(text, start)
			s := moduleSourceRe.FindStringSubmatchIndex(body)
			if s == nil {
				continue
			}
			source := body[s[2]:s[3]]
			if strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
				continue
			}
			if problem := moduleSourceProblem(source, body[s[4]:s[5]]); problem != "" {
				here = append(here, at{lineOf(text, start+s[2]), fmt.Sprintf("module source %s %s", quotedSource(source), problem)})
			}
			if strings.HasPrefix(source, "git::") {
				if v := moduleVersionRe.FindStringIndex(body); v != nil {
					here = append(here, at{lineOf(text, start+v[1]), "a git module source takes no version argument"})
				}
			}
		}
		for _, m := range ckvTF1SkipRe.FindAllStringIndex(text, -1) {
			here = append(here, at{lineOf(text, m[0]), "checkov:skip=CKV_TF_1 turns off the module pin check"})
		}
		sort.Slice(here, func(i, j int) bool {
			if here[i].line != here[j].line {
				return here[i].line < here[j].line
			}
			return here[i].why < here[j].why
		})
		for _, h := range here {
			found = append(found, drift{"tf-module-pin", fmt.Sprintf("%s:%d: %s", f.Path, h.line, h.why)})
		}
	}
	return found
}
