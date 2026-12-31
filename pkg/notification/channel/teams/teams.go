// Package teams sends messages to a Microsoft Teams channel, through a webhook.
package teams

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	goteams "github.com/atc0005/go-teams-notify/v2"
	notifyteams "github.com/nikoksr/notify/service/msteams"
	"github.com/updatecli/udash/pkg/httpclient"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
)

// maxSize keeps a message below the 28 KB Teams accepts, once written as a card. It
// counts the bytes of the text as JSON.
const maxSize = 22000

// Spec holds the settings of the channel.
type Spec struct {
	// URL is the webhook of the Teams channel, created with the Workflows app. It is a
	// secret by itself.
	URL     string
	URLEnv  string
	URLFile string
}

// Channel sends messages to a Microsoft Teams channel, through a webhook.
type Channel struct {
	url     string
	client  *http.Client
	service *notifyteams.MSTeams
	// connector tells the url is one of the former Office connectors. They answer 200 even to
	// a message they could not post, along with the reason. A workflow only answers 200 when
	// it was made to, with a text of its own.
	connector bool
}

var _ channel.Limited = (*Channel)(nil)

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
	// Otherwise it is only refused when sending. The reason holds the url, so it is left out.
	if !spec.IsHTTPURL(target) || goteams.NewTeamsClient().ValidateWebhook(target) != nil {
		return nil, errors.New("url is not a Microsoft Teams webhook url")
	}

	client := channel.NewWebhookClient()
	service := notifyteams.New()
	service.SetHTTPClient(client)
	service.SetUseragent(httpclient.UserAgent())
	// Without it, Teams cuts every line at the width of the card.
	service.WithWrapText(true)
	service.AddReceivers(target)

	// Already parsed by IsHTTPURL.
	parsed, _ := url.Parse(target)
	host := strings.ToLower(parsed.Hostname())
	connector := strings.HasSuffix(host, ".office.com") || strings.HasSuffix(host, ".office365.com")

	return &Channel{url: target, client: client, service: service, connector: connector}, nil
}

func (c *Channel) Fits(m channel.Message) bool {
	body := text.EscapeMarkdown(m.Text)
	return text.TruncateJSON(body, maxSize) == body
}

func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	// Teams reads the text as Markdown, where a single line break is only a space.
	body := strings.ReplaceAll(text.TruncateJSON(text.EscapeMarkdown(m.Text), maxSize), "\n", "\n\n")
	err := c.service.Send(ctx, text.EscapeMarkdown(m.Subject), body)
	if errors.Is(err, goteams.ErrInvalidWebhookURLResponseText) && !c.connector {
		return nil
	}
	return channel.RedactURL(err, c.url)
}
