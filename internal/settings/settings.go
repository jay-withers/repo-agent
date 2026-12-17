// Package settings is configuration and secret resolution.
//
// A set but empty variable wins over `.env`, so a test can pin STATE_TABLE to
// "". Secrets differ: an empty variable falls through to `.env`, then Parameter Store.
package settings

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// Settings is non-secret configuration. Anything here is safe in a log line.
type Settings struct {
	Environment string
	AWSRegion   string
	// The Parameter Store path secrets live under; empty means environment and `.env` only.
	SSMParameterPrefix string
	GitHubAPIURL       string
	GitHubGraphQLURL   string
	DeepSeekAPIURL     string
	// `deepseek-chat` is an undocumented alias for it that can be withdrawn without notice.
	DeepSeekModel string
	// Comma-separated topics whose repositories are skipped entirely.
	IgnoreTopics  string
	CatalogueRepo string
	CataloguePath string
	// The shared Renovate preset whose "Freeze" rules renovate.freeze_in_place reports.
	FreezeRepo string
	FreezePath string
	// The reusable workflows repository whose latest release pins are compared with.
	SharedWorkflowsRepo string
	// The template whose commitlint.config.js standard.drift compares with.
	TemplateRepo string
	// Empty switches history off.
	StateTable      string
	DigestEmailFrom string
	LogLevel        string
}

// IgnoredTopics is IgnoreTopics as a set, blanks and casing handled.
func (s Settings) IgnoredTopics() map[string]bool {
	topics := map[string]bool{}
	for _, t := range strings.Split(s.IgnoreTopics, ",") {
		if t = strings.TrimSpace(t); t != "" {
			topics[strings.ToLower(t)] = true
		}
	}
	return topics
}

var (
	mu      sync.Mutex
	cached  *Settings
	dotenv  map[string]string
	secrets = map[string]string{}
)

// Reset drops every cache: between invocations of a warm Lambda container, and in tests.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	cached, dotenv, secrets = nil, nil, map[string]string{}
}

// Get returns the settings, read once.
func Get() Settings {
	mu.Lock()
	defer mu.Unlock()
	if cached == nil {
		env := dotenvLocked()
		get := func(name, fallback string) string {
			if v, ok := os.LookupEnv(name); ok {
				return v
			}
			if v, ok := env[name]; ok {
				return v
			}
			return fallback
		}
		cached = &Settings{
			Environment:         get("ENVIRONMENT", "dev"),
			AWSRegion:           get("AWS_REGION", ""),
			SSMParameterPrefix:  get("SSM_PARAMETER_PREFIX", ""),
			GitHubAPIURL:        get("GITHUB_API_URL", "https://api.github.com"),
			GitHubGraphQLURL:    get("GITHUB_GRAPHQL_URL", "https://api.github.com/graphql"),
			DeepSeekAPIURL:      get("DEEPSEEK_API_URL", "https://api.deepseek.com"),
			DeepSeekModel:       get("DEEPSEEK_MODEL", "deepseek-flash"),
			IgnoreTopics:        get("IGNORE_TOPICS", "no-scan,tutorial"),
			CatalogueRepo:       get("CATALOGUE_REPO", "jay-withers/github-repos"),
			CataloguePath:       get("CATALOGUE_PATH", "terraform/terraform.tfvars"),
			FreezeRepo:          get("FREEZE_REPO", "jay-withers/renovate"),
			FreezePath:          get("FREEZE_PATH", "terraform.json"),
			SharedWorkflowsRepo: get("SHARED_WORKFLOWS_REPO", "jay-withers/workflows"),
			TemplateRepo:        get("TEMPLATE_REPO", "jay-withers/template-repo-base"),
			StateTable:          get("STATE_TABLE", ""),
			DigestEmailFrom:     get("DIGEST_EMAIL_FROM", "repo-agent <onboarding@resend.dev>"),
			LogLevel:            get("LOG_LEVEL", "INFO"),
		}
	}
	return *cached
}

func dotenvLocked() map[string]string {
	if dotenv == nil {
		dotenv = ParseDotenv(".env")
	}
	return dotenv
}

// ParseDotenv reads the `.env` forms this estate writes, including quoted
// values spanning lines (the App's private key). A missing file is an empty map.
func ParseDotenv(path string) map[string]string {
	values := map[string]string{}
	raw, err := os.ReadFile(path) //nolint:gosec // the working directory's own .env, by design
	if err != nil {
		return values
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimLeft(value, " \t")
		if value != "" && (value[0] == '"' || value[0] == '\'') {
			quote := value[0]
			body := value[1:]
			for closing(body, quote) < 0 && i+1 < len(lines) {
				i++
				body += "\n" + lines[i]
			}
			if end := closing(body, quote); end >= 0 {
				body = body[:end]
			}
			if quote == '"' {
				body = strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\\`, `\`).Replace(body)
			}
			values[key] = body
			continue
		}
		if j := strings.Index(value, " #"); j >= 0 {
			value = value[:j]
		}
		values[key] = strings.TrimSpace(value)
	}
	return values
}

// closing is the index of the unescaped closing quote in s, or -1.
func closing(s string, quote byte) int {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && quote == '"':
			i++
		case s[i] == quote:
			return i
		}
	}
	return -1
}

func envName(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// FromEnvironment is a secret from the environment, then `.env`; empty counts as absent.
func FromEnvironment(name string) string {
	variable := envName(name)
	if v := os.Getenv(variable); v != "" {
		return v
	}
	mu.Lock()
	defer mu.Unlock()
	return dotenvLocked()[variable]
}

// AWSConfig is the standard credential chain, in AWS_REGION.
func AWSConfig(ctx context.Context) (aws.Config, error) {
	return config.LoadDefaultConfig(ctx, config.WithRegion(Get().AWSRegion))
}

// ParameterGetter is swappable so tests never reach AWS. found is false for a missing parameter.
var ParameterGetter = func(ctx context.Context, path string) (value string, found bool, err error) {
	cfg, err := AWSConfig(ctx)
	if err != nil {
		return "", false, err
	}
	out, err := ssm.NewFromConfig(cfg).GetParameter(ctx, &ssm.GetParameterInput{
		Name:           aws.String(path),
		WithDecryption: aws.Bool(true),
	})
	var missing *types.ParameterNotFound
	if errors.As(err, &missing) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return aws.ToString(out.Parameter.Value), true, nil
}

// Secret fails, saying how to set it, when nothing holds it.
func Secret(name string) (string, error) {
	value, found, err := lookup(name)
	if err != nil || found {
		return value, err
	}
	if path := parameterPath(name); path != "" {
		return "", fmt.Errorf("%s is not in Parameter Store. Create %s as a SecureString in the AWS console", name, path)
	}
	return "", fmt.Errorf("%s is not set and no SSM_PARAMETER_PREFIX is configured. Set %s in .env locally, "+
		"or set SSM_PARAMETER_PREFIX to read it from Parameter Store", name, envName(name))
}

// OptionalSecret is "" when no source holds it. An auth or network error is
// still an error: "the credential is broken" must not look like "not configured".
func OptionalSecret(name string) (string, error) {
	value, _, err := lookup(name)
	return value, err
}

// parameterPath is "" when no prefix is configured.
func parameterPath(name string) string {
	prefix := Get().SSMParameterPrefix
	if prefix == "" {
		return ""
	}
	return strings.TrimRight(prefix, "/") + "/" + name
}

func lookup(name string) (value string, found bool, err error) {
	if v := FromEnvironment(name); v != "" {
		return v, true, nil
	}
	path := parameterPath(name)
	if path == "" {
		return "", false, nil
	}
	if v, ok := cachedSecret(name); ok {
		return v, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	value, found, err = ParameterGetter(ctx, path)
	if err != nil {
		return "", false, fmt.Errorf("reading %s from Parameter Store: %w", path, err)
	}
	if found {
		storeSecret(name, value)
	}
	return value, found, nil
}

func cachedSecret(name string) (string, bool) {
	mu.Lock()
	defer mu.Unlock()
	v, ok := secrets[name]
	return v, ok
}

func storeSecret(name, value string) {
	mu.Lock()
	defer mu.Unlock()
	secrets[name] = value
}
