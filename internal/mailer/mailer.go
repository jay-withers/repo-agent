// Package mailer sends the digest through Resend. A provider failure is the
// "failed" outcome, not an error. The recipient is never logged or returned.
package mailer

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/jay-withers/repo-agent/internal/fetch"
	"github.com/jay-withers/repo-agent/internal/jv"
	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
	"github.com/jay-withers/repo-agent/internal/settings"
)

var log = logging.Named("repoagent.mailer")

var ResendEndpoint = "https://api.resend.com/emails"

// Result is the outcome of one send: sent, failed or skipped.
type Result struct {
	Status     string
	ProviderID string
	Error      string
}

var address = regexp.MustCompile(`[^\s"'()<>@]+@[^\s"'()<>@]+`)

// Send is "skipped" when no DIGEST-EMAIL-TO is configured.
func Send(client *http.Client, subject, html, text string) (Result, error) {
	recipient, err := settings.OptionalSecret("DIGEST-EMAIL-TO")
	if err != nil {
		return Result{}, err
	}
	if recipient == "" {
		log.Info("no DIGEST-EMAIL-TO configured, not sending")
		return Result{Status: "skipped"}, nil
	}
	var addresses []string
	for _, a := range strings.Split(recipient, ",") {
		if a = strings.TrimSpace(a); a != "" {
			addresses = append(addresses, a)
		}
	}
	// Resend's 422 names the address, not the character; log neither address.
	for n, to := range addresses {
		for _, r := range to {
			if r > 0x7f {
				detail := fmt.Sprintf("recipient %d of %d contains U+%04X", n+1, len(addresses), r)
				log.Warn("DIGEST-EMAIL-TO is not plain ASCII: " + detail)
				return Result{Status: "failed", Error: "recipient is not plain ASCII: " + detail}, nil
			}
		}
	}
	key, err := settings.Secret("RESEND-API-KEY")
	if err != nil {
		return Result{}, err
	}
	raw, err := fetch.PostJSON(client, ResendEndpoint, map[string]any{
		"from":    settings.Get().DigestEmailFrom,
		"to":      addresses,
		"subject": subject,
		"html":    html,
		"text":    text,
	}, map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"})
	if err != nil {
		// Resend's reply can quote an address, and this reaches logs and the failure email.
		detail, _ := pyfmt.Truncate(address.ReplaceAllString(err.Error(), "<address>"), 500)
		log.Warn("digest email failed: " + detail)
		return Result{Status: "failed", Error: detail}, nil
	}
	return Result{Status: "sent", ProviderID: jv.Str(jv.Obj(raw), "id")}, nil
}
