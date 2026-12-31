// Package matrix sends messages to a Matrix room.
package matrix

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nikoksr/notify"
	notifymatrix "github.com/nikoksr/notify/service/matrix"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
	"maunium.net/go/mautrix/id"
)

// maxSize keeps a message well below the 64 KB of a Matrix event, which also holds
// what the servers add to it. It counts the bytes of the text as JSON.
const maxSize = 48000

// Spec holds the settings of the channel.
type Spec struct {
	// Homeserver is the url of the Matrix server of the user.
	Homeserver string
	// UserID is the user sending the messages, such as "@udash:example.com", who must have
	// joined the room.
	UserID string
	// RoomID is the internal id of the room, such as "!abc:example.com", not its alias.
	RoomID          string
	AccessToken     string
	AccessTokenEnv  string
	AccessTokenFile string
}

// Channel sends messages to a Matrix room.
type Channel struct {
	service    notify.Notifier
	homeserver string
	roomID     string
}

var _ channel.Limited = (*Channel)(nil)

// New builds a channel from its spec.
func New(raw map[string]any) (channel.Channel, error) {
	settings := Spec{}
	if err := spec.Decode(raw, &settings); err != nil {
		return nil, err
	}

	if !spec.IsHTTPURL(settings.Homeserver) {
		return nil, fmt.Errorf("homeserver must be an http or https url, got %q", settings.Homeserver)
	}
	if !strings.HasPrefix(settings.UserID, "@") {
		return nil, fmt.Errorf("userID must look like \"@udash:example.com\", got %q", settings.UserID)
	}
	if !strings.HasPrefix(settings.RoomID, "!") {
		return nil, fmt.Errorf("roomID must be the internal id of the room, which starts with \"!\", got %q", settings.RoomID)
	}

	token, err := spec.RequireSecret("accessToken", settings.AccessToken, settings.AccessTokenEnv, settings.AccessTokenFile)
	if err != nil {
		return nil, err
	}

	service, err := notifymatrix.New(id.UserID(settings.UserID), id.RoomID(settings.RoomID), settings.Homeserver, token)
	if err != nil {
		return nil, errors.New("the Matrix client refuses the homeserver, userID or roomID")
	}

	return &Channel{service: service, homeserver: settings.Homeserver, roomID: settings.RoomID}, nil
}

func (c *Channel) write(m channel.Message) string {
	// notify leaves the subject out.
	return text.BreakMentions(m.Subject + "\n\n" + m.Text)
}

func (c *Channel) Fits(m channel.Message) bool {
	body := c.write(m)
	return text.TruncateJSON(body, maxSize) == body
}

func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	err := c.service.Send(ctx, m.Subject, text.TruncateJSON(c.write(m), maxSize))
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("waiting for %s: %w", c.homeserver, ctx.Err())
	}
	// notify hides why it failed, so the message hints at what to check.
	return fmt.Errorf("%s refused the message, or could not be reached: check the access token and that the user joined %s: %w",
		c.homeserver, c.roomID, err)
}
