// Package webhook sends messages to any program, as JSON posted to a url.
package webhook

import (
	"context"
	"errors"
	"net/http"

	notifyhttp "github.com/nikoksr/notify/service/http"
	"github.com/updatecli/udash/pkg/httpclient"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
)

// payloadVersion is the version of payload, changed when a receiver could break.
const payloadVersion = 1

// Spec holds the settings of the channel.
type Spec struct {
	// URL receives the messages as POST requests. It often is a secret by itself.
	URL     string
	URLEnv  string
	URLFile string
	// Authorization is the value of the Authorization header, such as "Bearer xxx".
	Authorization     string
	AuthorizationEnv  string
	AuthorizationFile string
}

// payload is what a webhook receives.
type payload struct {
	Version int    `json:"version"`
	Rule    string `json:"rule"`
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
	Data    any    `json:"data,omitempty"`
}

// Channel sends messages to any program, as JSON posted to a url.
type Channel struct {
	url           string
	authorization string
	client        *http.Client
}

// New builds a channel from its spec.
func New(raw map[string]any) (channel.Channel, error) {
	settings := Spec{}
	if err := spec.Decode(raw, &settings); err != nil {
		return nil, err
	}

	target, err := spec.RequireSecret("url", settings.URL, settings.URLEnv, settings.URLFile)
	if err != nil {
		return nil, err
	}
	if !spec.IsHTTPURL(target) {
		return nil, errors.New("url must be an http or https url")
	}

	authorization, err := spec.ResolveSecret("authorization", settings.Authorization, settings.AuthorizationEnv, settings.AuthorizationFile)
	if err != nil {
		return nil, err
	}

	return &Channel{url: target, authorization: authorization, client: channel.NewWebhookClient()}, nil
}

func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	header := http.Header{}
	// Otherwise notify introduces itself.
	header.Set("User-Agent", httpclient.UserAgent())
	if c.authorization != "" {
		header.Set("Authorization", c.authorization)
	}

	service := notifyhttp.New()
	service.WithClient(c.client)
	service.AddReceivers(&notifyhttp.Webhook{
		URL:         c.url,
		Method:      http.MethodPost,
		ContentType: "application/json; charset=utf-8",
		Header:      header,
		BuildPayload: func(subject, text string) any {
			return payload{
				Version: payloadVersion,
				Rule:    m.Rule,
				Kind:    m.Kind,
				Subject: subject,
				Text:    text,
				Data:    m.Data,
			}
		},
	})

	return channel.RedactURL(service.Send(ctx, m.Subject, m.Text), c.url)
}
