// Package notification tells people about what Udash knows, such as a pull request which
// just opened, through services such as Matrix or email.
//
// A rule ties a Trigger, which decides what is worth telling, to the channels to tell. Both
// are picked by a kind in the configuration, see channelKinds and triggerKinds. A new
// service is a package below channel, and a new kind of rule a package below trigger, whose
// constructor is added there: sending each thing once, retrying and locking are done here
// for all of them.
package notification

import (
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/trigger"
)

// Channel sends messages to a service, and Message is what it sends.
type (
	Channel = channel.Channel
	Message = channel.Message
)

// Trigger decides what is worth telling, and Item is one such thing.
type (
	Trigger = trigger.Trigger
	Item    = trigger.Item
)
