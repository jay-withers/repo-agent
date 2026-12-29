// Package llm asks a model on Bedrock to order and explain what the checks already found.
//
// The model never establishes a fact: the reply is validated strictly, and the
// set of findings that goes in is the set that comes out. The step is off
// unless TRIAGE_MODEL is set.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"

	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
	"github.com/jay-withers/repo-agent/internal/settings"
)

var log = logging.Named("repoagent.llm")

// PromptFileBudget is each file's ceiling in the prompt, in characters.
var PromptFileBudget = map[string]int{"renovate": 2000, "readme": 1200, "dockerfile": 1200}

// MaxOutputTokens leaves headroom for the model's reasoning, which counts against
// it: at 4,000 one trial reply in three was all reasoning and no answer.
const MaxOutputTokens = 10_000

// Temperature is low, so priorities do not reshuffle weekly for no reason.
const Temperature = 0.2

// Prices are USD per million tokens (input, output) in London, hand-kept: the cost is an estimate.
var Prices = map[string][2]float64{
	"openai.gpt-oss-120b-1:0": {0.23, 0.93},
	"openai.gpt-oss-20b-1:0":  {0.11, 0.47},
}

const (
	callTimeout = 3 * time.Minute
	pingTimeout = 30 * time.Second
)

// MaxSuggestions is enforced here, not trusted to the prompt.
const MaxSuggestions = 4

// SystemPrompt is the triage model's instructions.
const SystemPrompt = `You are triaging the output of an automated GitHub repository scanner.

The findings below were produced by deterministic code, not by you. They are ` +
	`facts. Your job is to decide what matters most and to explain why, in the ` +
	`context of the whole estate.

Rules, all of them absolute:

1. Do not invent findings. Use only the ids you are given.
2. Do not restate counts, totals or lists. The email already renders a full ` +
	`table of every finding above your text, and repeating it wastes the only part ` +
	`of the message a human reads.
3. Do not describe what the scanner did. Describe what the maintainer should do.
4. Your summary is at most three sentences. Lead with the single most urgent ` +
	`thing, name the repository, and say what action it needs.
5. If nothing is genuinely urgent, say so plainly in one sentence rather than ` +
	`manufacturing concern.

You may also suggest improvements the scanner does not check for. These are ` +
	`opinions, are rendered separately from the findings, and are not counted ` +
	`anywhere. Rules for them:

6. Never restate a finding as a suggestion. The findings are already reported.
7. Never suggest something the scanner already checks: Renovate configuration ` +
	`and PR backlogs, README, LICENCE, description, CI presence, repository ` +
	`staleness, catalogue membership, Terraform lock platforms, action pinning, ` +
	`runner versions, shared Renovate preset, required checks nothing reports, ` +
	`pull request checks the catalogue does not require, workflow token permissions, ` +
	`pull_request_target misuse, Dockerfile base image pinning and USER, abandoned ` +
	`pull requests, stale branches, open CodeQL code scanning alerts, open secret ` +
	`scanning alerts, open Dependabot alerts, Actions secrets not rotated, Makefile ` +
	`targets, pre-commit hooks and their pins, commitlint config, workflow job timeouts ` +
	`and state-lock concurrency, Terraform module pins.
8. Be specific to what you were shown. "Add tests" is worthless; "the Dockerfile ` +
	`installs build tools into the runtime stage" is worth reading.
9. At most four. Fewer is better. An empty list is a fine answer.

Respond with JSON only, matching this shape:

{"summary": "<at most three sentences>", "order": ["<finding id>", ...], ` +
	`"themes": ["<short phrase>", ...], ` +
	`"suggestions": [{"repo": "<owner/name or empty for the estate>", ` +
	`"text": "<one sentence>"}, ...]}

` + "`order`" + ` lists every id you were given, most important first. ` + "`themes`" + ` is at ` +
	`most three short phrases naming patterns across repositories, or an empty list.
`

// Reply is the model's answer, validated.
type Reply struct {
	Summary     string
	Order       []string
	Themes      []string
	Suggestions []model.Suggestion
}

// errValidation marks a reply that does not match the schema.
var errValidation = errors.New("triage reply failed validation")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errValidation, fmt.Sprintf(format, args...))
}

// ParseReply validates the reply's types and lengths. Unknown fields are ignored.
func ParseReply(content string) (Reply, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &raw); err != nil || raw == nil {
		return Reply{}, invalid("not a JSON object")
	}
	var r Reply
	if v, ok := raw["summary"]; ok {
		if err := json.Unmarshal(v, &r.Summary); err != nil || string(v) == "null" {
			return Reply{}, invalid("summary is not a string")
		}
		if pyfmt.Len(r.Summary) > 2000 {
			return Reply{}, invalid("summary is over 2000 characters")
		}
	}
	strList := func(key string) ([]string, error) {
		v, ok := raw[key]
		if !ok {
			return nil, nil
		}
		var items []*string
		if err := json.Unmarshal(v, &items); err != nil || string(v) == "null" {
			return nil, invalid("%s is not a list of strings", key)
		}
		out := make([]string, len(items))
		for i, item := range items {
			if item == nil {
				return nil, invalid("%s holds a null", key)
			}
			out[i] = *item
		}
		return out, nil
	}
	var err error
	if r.Order, err = strList("order"); err != nil {
		return Reply{}, err
	}
	if r.Themes, err = strList("themes"); err != nil {
		return Reply{}, err
	}
	if len(r.Themes) > 3 {
		return Reply{}, invalid("more than three themes")
	}
	if v, ok := raw["suggestions"]; ok {
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(v, &items); err != nil || string(v) == "null" {
			return Reply{}, invalid("suggestions is not a list of objects")
		}
		for _, item := range items {
			if item == nil {
				return Reply{}, invalid("a suggestion is not an object")
			}
			var s model.Suggestion
			for key, limit := range map[string]int{"text": 400, "repo": 200} {
				field, ok := item[key]
				if !ok {
					continue
				}
				var value string
				if err := json.Unmarshal(field, &value); err != nil || string(field) == "null" {
					return Reply{}, invalid("suggestion %s is not a string", key)
				}
				if pyfmt.Len(value) > limit {
					return Reply{}, invalid("suggestion %s is over %d characters", key, limit)
				}
				if key == "text" {
					s.Text = value
				} else {
					s.Repo = value
				}
			}
			r.Suggestions = append(r.Suggestions, s)
		}
	}
	return r, nil
}

// Answer is one model reply, as Bedrock gave it.
type Answer struct {
	Text             string
	StopReason       string
	PromptTokens     int
	CompletionTokens int
}

// Converse is swappable so tests never reach AWS.
var Converse = func(ctx context.Context, modelID, system, prompt string, maxTokens int32) (Answer, error) {
	cfg, err := settings.AWSConfig(ctx)
	if err != nil {
		return Answer{}, err
	}
	out, err := bedrockruntime.NewFromConfig(cfg).Converse(ctx, &bedrockruntime.ConverseInput{
		ModelId: aws.String(modelID),
		System:  []types.SystemContentBlock{&types.SystemContentBlockMemberText{Value: system}},
		Messages: []types.Message{{
			Role:    types.ConversationRoleUser,
			Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: prompt}},
		}},
		InferenceConfig: &types.InferenceConfiguration{
			MaxTokens: aws.Int32(maxTokens), Temperature: aws.Float32(Temperature),
		},
		AdditionalModelRequestFields: document.NewLazyDocument(map[string]any{"reasoning_effort": "low"}),
	})
	if err != nil {
		return Answer{}, err
	}
	answer := Answer{StopReason: string(out.StopReason)}
	if out.Usage != nil {
		answer.PromptTokens = int(aws.ToInt32(out.Usage.InputTokens))
		answer.CompletionTokens = int(aws.ToInt32(out.Usage.OutputTokens))
	}
	if message, ok := out.Output.(*types.ConverseOutputMemberMessage); ok {
		for _, block := range message.Value.Content {
			// The reasoning arrives as a block of its own.
			if text, ok := block.(*types.ContentBlockMemberText); ok {
				answer.Text += text.Value
			}
		}
	}
	return answer, nil
}

// Ping proves the deployed function may call its model, for a one-token reply.
// A model that is only busy passes: it must not roll back a good release.
func Ping() error {
	modelID := settings.Get().TriageModel
	if modelID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	_, err := Converse(ctx, modelID, "Reply with ok.", "ok", 1)
	if err != nil && isTransient(err) {
		log.Warn(fmt.Sprintf("the triage model is busy, not checked: %s", err))
		return nil
	}
	return err
}

func isTransient(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var api smithy.APIError
	if !errors.As(err, &api) {
		return false
	}
	switch api.ErrorCode() {
	case "ThrottlingException", "ModelNotReadyException", "ModelTimeoutException":
		return true
	}
	return api.ErrorFault() == smithy.FaultServer
}

// Triage reorders findings and summarises them, or passes them through unchanged:
// a failed call costs the digest its commentary, never its findings.
func Triage(findings []model.Finding, repos []model.RepoSnapshot) model.TriageOutcome {
	modelID := settings.Get().TriageModel
	if len(findings) == 0 {
		return model.TriageOutcome{Findings: findings}
	}
	if modelID == "" {
		log.Info("no TRIAGE_MODEL, skipping triage")
		return model.TriageOutcome{Findings: findings}
	}
	reply, usage, err := ask(modelID, UserPrompt(findings, repos))
	if err != nil {
		log.Warn(fmt.Sprintf("triage failed, reporting findings unordered: %s", err))
		return model.TriageOutcome{Findings: findings, Usage: &model.TriageUsage{Model: modelID, Failed: true}}
	}
	return model.TriageOutcome{
		Findings:    apply(findings, reply),
		Summary:     strings.TrimSpace(reply.Summary),
		Themes:      reply.Themes,
		Usage:       &usage,
		Suggestions: suggestions(reply, repos),
	}
}

func suggestions(reply Reply, repos []model.RepoSnapshot) []model.Suggestion {
	known := map[string]bool{}
	for _, r := range repos {
		known[r.FullName] = true
	}
	var kept []model.Suggestion
	for _, item := range reply.Suggestions {
		text := strings.TrimSpace(item.Text)
		if text == "" {
			continue
		}
		repo := strings.TrimSpace(item.Repo)
		if repo != "" && !known[repo] {
			log.Warn("dropping suggestion about unknown repository " + pyfmt.Repr(repo))
			continue
		}
		kept = append(kept, model.Suggestion{Text: text, Repo: repo})
		if len(kept) == MaxSuggestions {
			break
		}
	}
	return kept
}

func ask(modelID, prompt string) (Reply, model.TriageUsage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	answer, err := Converse(ctx, modelID, SystemPrompt, prompt, MaxOutputTokens)
	if err != nil {
		return Reply{}, model.TriageUsage{}, err
	}
	usage := Usage(modelID, answer)
	cost := "unknown"
	if usage.CostUSD != nil {
		cost = fmt.Sprintf("$%.4f", *usage.CostUSD)
	}
	log.Info(fmt.Sprintf("triage used %d prompt / %d completion tokens, est. %s",
		usage.PromptTokens, usage.CompletionTokens, cost))
	// Before parsing: a truncated reply's JSON error would name a brace, not the cap.
	switch types.StopReason(answer.StopReason) {
	case types.StopReasonEndTurn:
	case types.StopReasonMaxTokens:
		return Reply{}, usage, fmt.Errorf(
			"reply hit the %d-token cap and was truncated; raise MaxOutputTokens or ask for less", MaxOutputTokens)
	default:
		return Reply{}, usage, fmt.Errorf("reply stopped early: %s", answer.StopReason)
	}
	reply, err := ParseReply(jsonObject(answer.Text))
	return reply, usage, err
}

// jsonObject drops a code fence or a line of prose around the object: nothing makes the model send JSON alone.
func jsonObject(text string) string {
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return text
	}
	return text[start : end+1]
}

// Usage has no cost for a model missing from Prices.
func Usage(modelID string, answer Answer) model.TriageUsage {
	usage := model.TriageUsage{
		Model: modelID, PromptTokens: answer.PromptTokens, CompletionTokens: answer.CompletionTokens,
	}
	if price, ok := Prices[modelID]; ok {
		cost := (float64(answer.PromptTokens)*price[0] + float64(answer.CompletionTokens)*price[1]) / 1_000_000
		usage.CostUSD = &cost
	}
	return usage
}

// apply reorders findings by the reply, keeping every one.
func apply(findings []model.Finding, reply Reply) []model.Finding {
	byID := map[string]model.Finding{}
	for _, f := range findings {
		byID[f.ID()] = f
	}
	seen := map[string]bool{}
	var ordered []model.Finding
	for _, id := range reply.Order {
		if f, ok := byID[id]; ok && !seen[id] {
			ordered = append(ordered, f)
			seen[id] = true
		}
	}
	var dropped []model.Finding
	for _, f := range findings {
		if !seen[f.ID()] {
			dropped = append(dropped, f)
		}
	}
	if len(dropped) > 0 {
		log.Warn(fmt.Sprintf("triage omitted %d finding(s); appending them", len(dropped)))
	}
	return append(ordered, dropped...)
}

// withheld replaces what a repository with a leaked secret would otherwise quote.
const withheld = "Withheld: this repository has an open secret scanning alert."

func hasOpenSecret(r model.RepoSnapshot) bool {
	return r.SecretAlerts != nil && len(*r.SecretAlerts) > 0
}

// UserPrompt is compact ensure_ascii JSON: the bytes the Python sent. A
// repository with an open secret scanning alert sends no file contents, and no
// finding detail that could quote them: the secret may be in any of it.
func UserPrompt(findings []model.Finding, repos []model.RepoSnapshot) string {
	byName := map[string]model.RepoSnapshot{}
	for _, r := range repos {
		byName[r.FullName] = r
	}
	names := map[string]bool{}
	for _, f := range findings {
		names[f.Repo] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)

	context := []any{}
	for _, name := range sorted {
		repo, ok := byName[name]
		// An unread repository's empty fields would read to the model as absent files.
		if !ok || repo.DetailUnread {
			continue
		}
		if hasOpenSecret(repo) {
			repo.RenovateConfig, repo.Readme, repo.Dockerfile = nil, nil, nil
		}
		context = append(context, pyfmt.Object{
			{Key: "repo", Value: name},
			{Key: "description", Value: repo.Description},
			{Key: "private", Value: repo.Private},
			{Key: "workflows", Value: append([]string{}, repo.WorkflowNames()...)},
			{Key: "open_renovate_prs", Value: len(repo.RenovatePRs())},
			{Key: "last_release", Value: repo.LastRelease},
			{Key: "renovate_config", Value: clip(repo.RenovateConfig, "renovate")},
			{Key: "readme", Value: clip(repo.Readme, "readme")},
			{Key: "dockerfile", Value: clip(repo.Dockerfile, "dockerfile")},
		})
	}
	items := make([]any, len(findings))
	for i, f := range findings {
		detail := f.Detail
		if f.PromptDetail != nil {
			detail = *f.PromptDetail
		} else if hasOpenSecret(byName[f.Repo]) {
			detail = withheld
		}
		items[i] = pyfmt.Object{
			{Key: "id", Value: f.ID()},
			{Key: "repo", Value: f.Repo},
			{Key: "check", Value: f.Check},
			{Key: "severity", Value: f.Severity},
			{Key: "title", Value: f.Title},
			{Key: "detail", Value: detail},
			{Key: "age_days", Value: f.AgeDays},
		}
	}
	return pyfmt.JSON(pyfmt.Object{
		{Key: "findings", Value: items},
		{Key: "repositories", Value: context},
	}, 0)
}

func clip(text *string, budget string) *string {
	if text == nil || *text == "" {
		return nil
	}
	if cut, truncated := pyfmt.Truncate(*text, PromptFileBudget[budget]); truncated {
		return model.Ptr(cut + "\n… [truncated]")
	}
	return text
}
