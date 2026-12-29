// Package discord sends messages to a Discord channel, as a bot.
package discord

import (
	"context"
	"errors"
	"fmt"

	"github.com/bwmarrin/discordgo"
	"github.com/updatecli/udash/pkg/httpclient"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
)

// maxLength is the longest message Discord accepts.
const maxLength = 2000

// Spec holds the settings of the channel.
type Spec struct {
	// ChannelID is the id of the channel, a number written as a string. There is a single
	// one for the same reason as for Slack.
	ChannelID string
	// Token is the token of a bot allowed to send messages in the channel.
	Token     string
	TokenEnv  string
	TokenFile string
}

// Channel sends messages to a Discord channel, as a bot.
type Channel struct {
	session   *discordgo.Session
	channelID string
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

	// It is only used for its HTTP calls, it never opens a connection to the gateway.
	session, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, fmt.Errorf("creating the Discord session: %w", err)
	}
	session.Client = httpclient.New(channel.SendTimeout)
	// Trying again is up to the rules, which wait longer and give up in the end.
	session.MaxRestRetries = 0
	session.ShouldRetryOnRateLimit = false

	return &Channel{session: session, channelID: settings.ChannelID}, nil
}

// content returns the message Discord gets, before it is cut to maxLength.
func (c *Channel) content(m channel.Message) string {
	subject := text.EscapeMarkdown(text.BreakMentions(m.Subject))
	// A title can be long enough to leave no room for the text.
	return text.Truncate(subject, maxLength/4) + "\n" + text.EscapeMarkdown(text.BreakMentions(m.Text))
}

func (c *Channel) Fits(m channel.Message) bool {
	return text.Length(c.content(m)) <= maxLength
}

// Send does not rely on notify, which leaves ctx out: a message it was given up on could
// still be sent. The library also waits for the rate limit to pass without following ctx,
// hence channel.SendUntilDone. The request then fails, since ctx is done.
func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	message := &discordgo.MessageSend{
		Content: text.Truncate(c.content(m), maxLength),
		// Nobody is ever mentioned.
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}},
	}

	return channel.SendUntilDone(ctx, "Discord", func() error {
		_, err := c.session.ChannelMessageSendComplex(c.channelID, message, discordgo.WithContext(ctx))
		return err
	})
}
