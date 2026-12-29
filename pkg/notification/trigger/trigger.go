// Package trigger holds what the kinds of rules have in common: what they implement, and the
// helpers to read the labels and repositories they select, and to search and list the pull
// requests.
//
// Each kind is a package below this one, whose New builds a Trigger from its spec.
package trigger

import (
	"context"
	"time"

	"github.com/updatecli/udash/pkg/notification/channel"
)

const (
	// SearchDays is how far back the reports are read, as the frontend does by default.
	SearchDays = 7
	// MaxListed is how many entries a list of a message holds.
	MaxListed = 20
	// maxTitleLength cuts a title which would leave no room for the rest of a message.
	maxTitleLength = 300
)

// Item is something worth telling about once.
type Item struct {
	// Key identifies the item from one evaluation to the next, among those of its rule.
	Key string
	// Data is what the trigger needs to describe the item.
	Data any
	// Muted tells the item needs no message, now nor later, such as a pull request
	// somebody acknowledged before the channels were told about it.
	Muted bool
	// Due is when the item became worth telling, if known. A rule which was created or
	// evaluated before then tells about it, even when it changed in between.
	Due time.Time
}

// Trigger decides what is worth telling.
type Trigger interface {
	// Items lists everything the rule matches at now, told already or not. It is called
	// on every evaluation, so it must be cheap.
	Items(ctx context.Context, now time.Time) ([]Item, error)
	// Message describes items, which a channel was not told about yet. It returns nil
	// when they need no message after all.
	Message(ctx context.Context, items []Item, now time.Time) (*channel.Message, error)
	// Settings returns what the trigger matches and when, ready to be marshaled as JSON. The
	// rule counts as changed when it does, so it is the same however the spec writes it.
	Settings() any
}

// Backlogger is a Trigger whose Items leave out what is too old, although it can match again
// later, such as an open pull request whose pipeline seldom runs.
type Backlogger interface {
	// Backlog lists everything which is not news when the rule starts, however old. It is
	// only called then.
	Backlog(ctx context.Context) ([]Item, error)
}

// Context is what a trigger gets on top of its own settings.
type Context struct {
	// BaseURL is the url of the Udash frontend, or empty when it is not known.
	BaseURL string
}
