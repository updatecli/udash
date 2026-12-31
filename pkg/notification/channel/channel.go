// Package channel holds what the integrations with the services Udash sends messages to have
// in common: what they implement, and the helpers to call a webhook and report errors.
//
// Each integration is a package below this one, whose New builds a Channel from its spec.
package channel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/updatecli/udash/pkg/httpclient"
	"github.com/updatecli/udash/pkg/notification/text"
)

// SendTimeout is how long a channel has to accept a message, unless it is a Slow one.
const SendTimeout = 30 * time.Second

// Message is what a channel is told.
type Message struct {
	// Rule is the name of the rule sending the message, and Kind its kind.
	Rule string
	Kind string
	// Subject is a single line of plain text.
	Subject string
	// Text is the plain text body.
	Text string
	// Data is the same content for programs. Only the webhook channel sends it, as JSON.
	Data any
}

// Channel sends messages to a service.
type Channel interface {
	// Send sends m, and gives up once ctx is done. Its error must not hold any secret: it
	// is logged and stored.
	Send(ctx context.Context, m Message) error
}

// Limited is a Channel with a limit on the size of a message.
type Limited interface {
	// Fits tells whether m can be sent whole.
	Fits(m Message) bool
}

// Slow is a Channel which can need more than SendTimeout to accept a message.
type Slow interface {
	Timeout() time.Duration
}

// Addressed is a Channel whose messages go to a list of recipients, which a rule can replace.
type Addressed interface {
	// HasRecipients tells whether the channel has recipients of its own.
	HasRecipients() bool
	// WithRecipients returns a copy of the channel for other recipients.
	WithRecipients(recipients []string) (Channel, error)
}

// NewWebhookClient returns a client which reports a redirection as an answer, rather than
// following it to somewhere the configuration does not name.
func NewWebhookClient() *http.Client {
	client := httpclient.New(SendTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

// RedactURL removes target, the url of a webhook which often is a secret, from err. The
// libraries and net/http add it to their errors.
func RedactURL(err error, target string) error {
	if err == nil {
		return nil
	}

	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("calling the webhook: %w", urlErr.Err)
	}
	return errors.New(strings.ReplaceAll(err.Error(), target, "the webhook"))
}

// SendUntilDone runs send, which can be late to follow ctx, and gives up on it once ctx is
// done. It must not send anything from then on.
func SendUntilDone(ctx context.Context, server string, send func() error) error {
	done := make(chan error, 1)
	go func() { done <- send() }()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("waiting for %s: %w", server, ctx.Err())
	}
}

// maxErrorLength cuts an error holding the whole answer of a server.
const maxErrorLength = 500

// CleanError makes err fit to be logged and stored. The answer of a server which some
// errors hold can be long, or hold bytes which postgres refuses in a text.
func CleanError(err error) error {
	if err == nil {
		return nil
	}

	reason := strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "\uFFFD"), "\x00", "")
	reason = strings.TrimSpace(text.Truncate(reason, maxErrorLength))
	if reason == err.Error() {
		return err
	}
	return errors.New(reason)
}
