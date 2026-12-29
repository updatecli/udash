// Package slack sends messages to a Slack channel.
package slack

import (
	"context"
	"errors"
	"strings"

	"github.com/nikoksr/notify"
	notifyslack "github.com/nikoksr/notify/service/slack"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
)

// Spec holds the settings of the channel.
type Spec struct {
	// ChannelID is the id of the Slack channel, such as C0123456789. There is a single one
	// because notify stops at the first which fails, and trying again would repeat the
	// message in the ones before it.
	ChannelID string
	// Token is a bot token granted chat:write.
	Token     string
	TokenEnv  string
	TokenFile string
}

// Channel sends messages to a Slack channel.
type Channel struct {
	service notify.Notifier
}

var _ channel.Limited = (*Channel)(nil)

// New builds a channel from its spec.
func New(raw map[string]any) (channel.Channel, error) {
	settings := Spec{}
	if err := spec.Decode(raw, &settings); err != nil {
		return nil, err
	}

	if settings.ChannelID == "" {
		return nil, errors.New("channelID is required")
	}

	token, err := spec.RequireSecret("token", settings.Token, settings.TokenEnv, settings.TokenFile)
	if err != nil {
		return nil, err
	}

	service := notifyslack.New(token)
	service.AddReceivers(settings.ChannelID)

	return &Channel{service: service}, nil
}

// escaper escapes what Slack interprets, such as "<!channel>" which notifies every
// member of the channel. notify sends the text as is.
var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// maxLength keeps a message below the 40000 characters after which Slack cuts it.
const maxLength = 38000

func (c *Channel) Fits(m channel.Message) bool {
	return text.Length(escaper.Replace(m.Text)) <= maxLength
}

func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	return c.service.Send(ctx, escaper.Replace(m.Subject), text.Truncate(escaper.Replace(m.Text), maxLength))
}
