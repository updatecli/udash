// Package mattermost sends messages to a Mattermost channel.
package mattermost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	notifymattermost "github.com/nikoksr/notify/service/mattermost"
	"github.com/updatecli/udash/pkg/httpclient"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
)

// maxLength is the longest message Mattermost accepts.
const maxLength = 16383

// Spec holds the settings of the channel.
type Spec struct {
	// Server is the url of the Mattermost server.
	Server string
	// ChannelID is the id of the channel, not its name. There is a single one for the same
	// reason as for Slack.
	ChannelID string
	// Token is the token of a bot, or a personal access token, which can post there.
	Token     string
	TokenEnv  string
	TokenFile string
}

// Channel sends messages to a Mattermost channel.
type Channel struct {
	service *notifymattermost.Service
}

var _ channel.Limited = (*Channel)(nil)

// New builds a channel from its spec.
func New(raw map[string]any) (channel.Channel, error) {
	settings := Spec{}
	if err := spec.Decode(raw, &settings); err != nil {
		return nil, err
	}

	if !spec.IsHTTPURL(settings.Server) {
		return nil, fmt.Errorf("server must be an http or https url, got %q", settings.Server)
	}
	if settings.ChannelID == "" {
		return nil, errors.New("channelID is required")
	}

	token, err := spec.RequireSecret("token", settings.Token, settings.TokenEnv, settings.TokenFile)
	if err != nil {
		return nil, err
	}

	service := notifymattermost.New(strings.TrimRight(settings.Server, "/"))
	service.AddReceivers(settings.ChannelID)
	// notify can only log in with a password. Setting the header is what it does with the
	// token it then gets.
	service.PreSend(func(req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", httpclient.UserAgent())
		return nil
	})

	return &Channel{service: service}, nil
}

func (c *Channel) write(m channel.Message) (subject, body string) {
	return text.EscapeMarkdown(text.BreakAllMentions(m.Subject)), text.EscapeMarkdown(text.BreakAllMentions(m.Text))
}

func (c *Channel) Fits(m channel.Message) bool {
	subject, body := c.write(m)
	return text.Length(subject)+1+text.Length(body) <= maxLength
}

func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	subject, body := c.write(m)
	return c.service.Send(ctx, subject, text.Truncate(body, maxLength-text.Length(subject)-1))
}
