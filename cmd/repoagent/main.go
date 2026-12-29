// Command repoagent: `repoagent scan|render|state|suppress|unsuppress|restore|selfcheck`,
// or a Lambda handler for `{"command": "scan"}`.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/jay-withers/repo-agent/internal/digest"
	"github.com/jay-withers/repo-agent/internal/fetch"
	"github.com/jay-withers/repo-agent/internal/github"
	"github.com/jay-withers/repo-agent/internal/llm"
	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
	"github.com/jay-withers/repo-agent/internal/scan"
	"github.com/jay-withers/repo-agent/internal/settings"
	"github.com/jay-withers/repo-agent/internal/state"
)

var (
	cliLog   = logging.Named("repoagent.cli")
	stateLog = logging.Named("repoagent.state")
	selfLog  = logging.Named("repoagent.selfcheck")
)

// version is the release, set by `make build`.
var version string

func main() {
	if version != "" {
		_ = os.Setenv("IMAGE_TAG", version)
	}
	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		lambda.Start(handle)
		return
	}
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

type event struct {
	Command string `json:"command"`
}

// handle defaults to selfcheck, so a test event from the console never sends an email.
func handle(_ context.Context, e event) error {
	// A warm container keeps last time's settings, secrets and token.
	settings.Reset()
	github.ResetCache()
	startLogging(os.Stdout)

	switch e.Command {
	case "", "selfcheck":
		return selfcheck()
	case "scan":
		_, err := scanOnce("scan")
		return err
	}
	return fmt.Errorf("unknown command %s: the event takes scan or selfcheck", pyfmt.Repr(e.Command))
}

func startLogging(w io.Writer) {
	slog.SetDefault(slog.New(logging.NewHandler(w, settings.Get().LogLevel, "repoagent")))
}

// scanOnce only sends the digest for `scan`.
func scanOnce(command string) (model.ScanResult, error) {
	result, err := scan.Run(fetch.NewClient(), command == "scan")
	if err != nil {
		cliLog.Errorf("repoagent %s failed: %s", command, err)
	}
	return result, err
}

const usage = `usage: repoagent {scan,render,state,suppress,unsuppress,restore,selfcheck} ...

  scan        scan every repository and email the digest
  render      scan and print the digest, sending nothing
  state       print what the scan remembers between runs
  suppress    stop reporting one finding, with a reason
              repoagent suppress FINDING_ID --reason REASON [--until YYYY-MM-DD]
  unsuppress  start reporting a finding again
              repoagent unsuppress FINDING_ID
  restore     replace what the scan remembers with a state document from stdin
              repoagent restore [--force] < state.json
              --force replaces state the table already holds
  selfcheck   check settings, secrets and storage as a job would, doing nothing
`

type args struct {
	command   string
	findingID string
	reason    *string
	until     *string
	force     bool
}

// parse accepts options before or after the positional, as argparse did. Usage errors exit 2.
func parse(argv []string) (args, error) {
	if len(argv) == 0 {
		return args{}, errors.New("the following arguments are required: command")
	}
	a := args{command: argv[0]}
	switch a.command {
	case "scan", "render", "state", "selfcheck", "suppress", "unsuppress", "restore":
	case "-h", "--help":
		return args{command: "help"}, nil
	default:
		return args{}, fmt.Errorf("argument command: invalid choice: %s", pyfmt.Repr(a.command))
	}
	var positional []string
	rest := argv[1:]
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if arg == "-h" || arg == "--help" {
			return args{command: "help"}, nil
		}
		if arg == "--force" && a.command == "restore" {
			a.force = true
			continue
		}
		if !strings.HasPrefix(arg, "--") || a.command != "suppress" {
			if strings.HasPrefix(arg, "-") {
				return args{}, fmt.Errorf("unrecognized arguments: %s", arg)
			}
			positional = append(positional, arg)
			continue
		}
		name, value, inline := strings.Cut(arg[2:], "=")
		if name != "reason" && name != "until" {
			return args{}, fmt.Errorf("unrecognized arguments: %s", arg)
		}
		if !inline {
			if i+1 >= len(rest) {
				return args{}, fmt.Errorf("argument --%s: expected one argument", name)
			}
			i++
			value = rest[i]
		}
		if name == "reason" {
			a.reason = &value
		} else {
			a.until = &value
		}
	}
	switch a.command {
	case "suppress", "unsuppress":
		if len(positional) != 1 {
			return args{}, errors.New("the following arguments are required: finding_id")
		}
		a.findingID = positional[0]
		// Required: in six months a suppression without a reason looks like a bug.
		if a.command == "suppress" && a.reason == nil {
			return args{}, errors.New("the following arguments are required: --reason")
		}
	default:
		if len(positional) > 0 {
			return args{}, fmt.Errorf("unrecognized arguments: %s", strings.Join(positional, " "))
		}
	}
	return a, nil
}

func run(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a, err := parse(argv)
	if err != nil {
		_, _ = fmt.Fprint(stderr, usage)
		_, _ = fmt.Fprintf(stderr, "repoagent: error: %s\n", err)
		return 2
	}
	if a.command == "help" {
		_, _ = fmt.Fprint(stdout, usage)
		return 0
	}

	startLogging(stdout)

	// Exit non-zero on SIGTERM so the execution is marked failed for the job-failure alert.
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)
	defer signal.Stop(terminated)
	go func() {
		if sig, ok := <-terminated; ok {
			cliLog.Errorf("repoagent %s failed: terminated by signal %d", a.command, sig)
			os.Exit(1)
		}
	}()

	switch a.command {
	case "state", "suppress", "unsuppress":
		return stateCommand(a, stdout)
	case "restore":
		if err := restore(stdin, a.force); err != nil {
			stateLog.Errorf("nothing was restored: %s", err)
			return 1
		}
		return 0
	case "selfcheck":
		if selfcheck() != nil {
			return 1
		}
		return 0
	}

	result, err := scanOnce(a.command)
	if err != nil {
		return 1
	}
	if a.command == "render" {
		_, _ = fmt.Fprintln(stdout, digest.Text(result))
	}
	return 0
}

// stateCommand reports failure: a silent no-op would leave someone believing they had suppressed a finding.
func stateCommand(a args, stdout io.Writer) int {
	store, err := state.Load()
	if err != nil {
		stateLog.Errorf("could not read the state document; nothing was changed: %s", err)
		return 1
	}
	if a.command == "state" {
		_, _ = fmt.Fprintln(stdout, store.ToJSON())
		return 0
	}
	if a.command == "unsuppress" {
		if _, ok := store.Suppressed[a.findingID]; !ok {
			stateLog.Error(a.findingID + " is not suppressed")
			return 1
		}
		delete(store.Suppressed, a.findingID)
	} else {
		if a.until != nil {
			if _, ok := state.ParseDate(*a.until); !ok {
				stateLog.Errorf("--until %s is not a YYYY-MM-DD date", pyfmt.Repr(*a.until))
				return 1
			}
		}
		// Warn rather than refuse: pre-suppressing a finding that may come back is legitimate.
		if _, ok := store.Findings[a.findingID]; !ok {
			stateLog.Warn(a.findingID + " is not a finding this run knows about")
		}
		store.Suppressed[a.findingID] = state.Suppression{
			Reason: *a.reason,
			Until:  a.until,
			Added:  model.Now().Format("2006-01-02"),
		}
	}
	if err := state.Save(store); err != nil {
		stateLog.Errorf("could not write the state document; nothing was changed: %s", err)
		return 1
	}
	stateLog.Info(fmt.Sprintf("state updated: %s %sed", a.findingID, a.command))
	return 0
}

// restore refuses a document with nothing in it: FromJSON reads `{}` without complaint.
func restore(stdin io.Reader, force bool) error {
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	doc, err := state.FromJSON(raw)
	if err != nil {
		return fmt.Errorf("stdin is not a state document: %w", err)
	}
	if len(doc.Findings)+len(doc.Suppressed) == 0 {
		return errors.New("the document on stdin has no findings or suppressions")
	}
	if !force {
		exists, err := state.Exists()
		if err != nil {
			return fmt.Errorf("could not check for existing state (--force skips the check): %w", err)
		}
		if exists {
			return errors.New("the table already holds state; --force replaces it")
		}
	}
	if err := state.Save(doc); err != nil {
		return err
	}
	stateLog.Infof("state restored: %d known finding(s), %d suppression(s)", len(doc.Findings), len(doc.Suppressed))
	return nil
}

// selfSecrets: add one here when the scan starts reading it.
var (
	selfSecrets         = []string{"GITHUB-APP-ID", "GITHUB-APP-PRIVATE-KEY", "RESEND-API-KEY"}
	selfOptionalSecrets = []string{"DIGEST-EMAIL-TO"}
)

type selfCheck struct {
	label string
	check func() error
}

func selfChecks() []selfCheck {
	checks := []selfCheck{{"settings", func() error { settings.Get(); return nil }}}
	for _, name := range selfSecrets {
		checks = append(checks, selfCheck{"secret " + name, func() error {
			v, err := settings.Secret(name)
			if err == nil && v == "" {
				err = errors.New("resolved to an empty value")
			}
			return err
		}})
	}
	for _, name := range selfOptionalSecrets {
		checks = append(checks, selfCheck{"secret " + name + " (optional)", func() error {
			_, err := settings.OptionalSecret(name)
			return err
		}})
	}
	return append(checks,
		// A real call: the App's key, its installation and GitHub all work.
		selfCheck{"github app token", func() error { _, err := github.Token(fetch.NewClient()); return err }},
		selfCheck{"triage model", llm.Ping},
		selfCheck{"storage", func() error { _, err := state.Load(); return err }},
	)
}

// selfcheck proves the deployed job could do a real run, and does nothing.
func selfcheck() error {
	failed := 0
	for _, c := range selfChecks() {
		if err := c.check(); err != nil {
			failed++
			msg, _ := pyfmt.Truncate(err.Error(), 300)
			selfLog.Error(fmt.Sprintf("selfcheck: FAIL %s: %s", c.label, msg))
		} else {
			selfLog.Info("selfcheck: ok " + c.label)
		}
	}
	if failed > 0 {
		err := fmt.Errorf("selfcheck: %d check(s) failed", failed)
		selfLog.Error(err.Error())
		return err
	}
	selfLog.Info("selfcheck: all checks passed")
	return nil
}
