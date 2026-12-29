package notification

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/channel/discord"
	"github.com/updatecli/udash/pkg/notification/channel/email"
	"github.com/updatecli/udash/pkg/notification/channel/matrix"
	"github.com/updatecli/udash/pkg/notification/channel/mattermost"
	"github.com/updatecli/udash/pkg/notification/channel/slack"
	"github.com/updatecli/udash/pkg/notification/channel/teams"
	"github.com/updatecli/udash/pkg/notification/channel/webhook"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/trigger"
	"github.com/updatecli/udash/pkg/notification/trigger/digest"
	"github.com/updatecli/udash/pkg/notification/trigger/pullrequest"
)

const (
	// DefaultInterval is the time between two evaluations of the rules.
	DefaultInterval = 5 * time.Minute
	// MinInterval prevents the server from evaluating the rules in a tight loop.
	MinInterval = time.Minute
	// maxRecipients is the most recipients a rule can set.
	maxRecipients = 50
)

// Options holds the notification settings.
type Options struct {
	// Interval is the time between two evaluations of the rules by the server.
	Interval time.Duration
	// BaseURL is the url of the Udash frontend, which the messages link to. Without it they
	// hold no link to Udash.
	BaseURL string
	// Channels lists where messages can be sent.
	Channels []ChannelOptions
	// Rules lists what to send, and to which channels. The API can add others, but never
	// changes these.
	Rules []RuleOptions

	channels map[string]Channel
	rules    []rule
}

// ChannelOptions configures a channel.
type ChannelOptions struct {
	// Name is what the rules call the channel.
	Name string
	// Kind is the service, one of those listed in channelKinds.
	Kind string
	// Spec holds the settings of that kind.
	Spec map[string]any
	// Unknown gets every other setting of the configuration, which Init refuses.
	Unknown map[string]any `mapstructure:",remain"`
}

// RuleOptions configures a rule.
type RuleOptions struct {
	// Name identifies the rule. Renaming a rule makes it a new one.
	Name string
	// Kind is what the rule tells about, one of those listed in triggerKinds.
	Kind string
	// Channels lists the names of the channels to tell.
	Channels []string
	// Recipients lists the email addresses that replace those of the email channels.
	Recipients []string
	// Spec holds the settings of that kind.
	Spec map[string]any
	// Unknown gets every other setting of the configuration, which Init refuses.
	Unknown map[string]any `mapstructure:",remain"`
}

// rule is a rule ready to be evaluated.
type rule struct {
	// key is what the database knows the rule as.
	key      string
	name     string
	kind     string
	channels []string
	// addressed holds the channels which send to the recipients of the rule.
	addressed map[string]Channel
	// hash changes along with the configuration of the rule.
	hash    string
	trigger Trigger
	// These are only set on a rule managed from the API.
	id        *uuid.UUID
	createdAt time.Time
	savedAt   time.Time
}

// channelKinds lists how to build each kind of channel from its spec.
var channelKinds = map[string]func(spec map[string]any) (Channel, error){
	"discord":    discord.New,
	"email":      email.New,
	"matrix":     matrix.New,
	"mattermost": mattermost.New,
	"slack":      slack.New,
	"teams":      teams.New,
	"webhook":    webhook.New,
}

// triggerKinds lists how to build each kind of rule from its spec.
var triggerKinds = map[string]func(spec map[string]any, c trigger.Context) (Trigger, error){
	"digest":      digest.New,
	"pullrequest": pullrequest.New,
}

// Init fills in the defaults and the environment variable fallbacks, builds the channels
// and the rules, and reports what it cannot make sense of.
func (o *Options) Init() error {
	if o.Interval == 0 {
		if value := os.Getenv("UDASH_NOTIFICATION_INTERVAL"); value != "" {
			interval, err := time.ParseDuration(value)
			if err != nil {
				return fmt.Errorf("parsing UDASH_NOTIFICATION_INTERVAL: %w", err)
			}
			o.Interval = interval
		}
	}

	if o.Interval == 0 {
		o.Interval = DefaultInterval
	}

	if o.Interval < MinInterval {
		return fmt.Errorf("notification interval must be at least %s, got %s", MinInterval, o.Interval)
	}

	if o.BaseURL == "" {
		o.BaseURL = os.Getenv("UDASH_NOTIFICATION_BASE_URL")
	}

	if o.BaseURL != "" {
		if !spec.IsHTTPURL(o.BaseURL) {
			return fmt.Errorf("notification baseURL must be an http or https url, got %q", o.BaseURL)
		}
		o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	}

	if err := o.initChannels(); err != nil {
		return err
	}

	return o.initRules()
}

func (o *Options) initChannels() error {
	o.channels = map[string]Channel{}
	for i, c := range o.Channels {
		if c.Name == "" {
			return fmt.Errorf("notification channel #%d has no name", i+1)
		}
		if _, found := o.channels[c.Name]; found {
			return fmt.Errorf("notification channel %q is defined twice", c.Name)
		}
		if err := refuseUnknown(c.Unknown); err != nil {
			return fmt.Errorf("notification channel %q: %w", c.Name, err)
		}

		build, found := channelKinds[c.Kind]
		if !found {
			return fmt.Errorf("notification channel %q: %w", c.Name, unknownKind(c.Kind, channelKinds))
		}

		channel, err := build(c.Spec)
		if err != nil {
			return fmt.Errorf("notification channel %q: %w", c.Name, err)
		}
		o.channels[c.Name] = channel
	}
	return nil
}

func (o *Options) initRules() error {
	o.rules = nil
	names := map[string]bool{}
	for i, r := range o.Rules {
		if r.Name == "" {
			return fmt.Errorf("notification rule #%d has no name", i+1)
		}
		if names[r.Name] {
			return fmt.Errorf("notification rule %q is defined twice", r.Name)
		}
		names[r.Name] = true
		if strings.HasPrefix(r.Name, database.NotificationAPIRulePrefix) {
			return fmt.Errorf("notification rule %q: a name cannot start with %q", r.Name, database.NotificationAPIRulePrefix)
		}

		built, err := o.buildRule(r)
		if err != nil {
			return fmt.Errorf("notification rule %q: %w", r.Name, err)
		}
		o.rules = append(o.rules, built)
	}
	return nil
}

// buildRule makes a rule ready to be evaluated. Its channels must be built already.
func (o Options) buildRule(r RuleOptions) (rule, error) {
	if err := refuseUnknown(r.Unknown); err != nil {
		return rule{}, err
	}

	build, found := triggerKinds[r.Kind]
	if !found {
		return rule{}, unknownKind(r.Kind, triggerKinds)
	}

	if len(r.Channels) == 0 {
		return rule{}, errors.New("no channel set")
	}
	for _, name := range r.Channels {
		if _, found := o.channels[name]; !found {
			return rule{}, fmt.Errorf("channel %q is not defined", name)
		}
	}
	channels := slices.Compact(slices.Sorted(slices.Values(r.Channels)))

	recipients := slices.Compact(slices.Sorted(slices.Values(r.Recipients)))
	addressed, err := o.addressChannels(channels, recipients)
	if err != nil {
		return rule{}, err
	}

	trigger, err := build(r.Spec, trigger.Context{BaseURL: o.BaseURL})
	if err != nil {
		return rule{}, err
	}

	// Marshaling a map sorts its keys, so the same settings always give the same hash.
	definition, err := json.Marshal([]any{r.Kind, channels, recipients, trigger.Settings()})
	if err != nil {
		return rule{}, err
	}
	hash := sha256.Sum256(definition)

	return rule{
		key:       r.Name,
		name:      r.Name,
		kind:      r.Kind,
		channels:  channels,
		addressed: addressed,
		hash:      hex.EncodeToString(hash[:]),
		trigger:   trigger,
	}, nil
}

// addressChannels returns copies of the email channels of a rule, set to its own recipients. The
// original channels do not change, since other rules use them.
func (o Options) addressChannels(channels, recipients []string) (map[string]Channel, error) {
	if len(recipients) > maxRecipients {
		return nil, fmt.Errorf("at most %d recipients, got %d", maxRecipients, len(recipients))
	}

	addressed := map[string]Channel{}
	for _, name := range channels {
		c, ok := o.channels[name].(channel.Addressed)
		if !ok {
			continue
		}
		if len(recipients) == 0 {
			if !c.HasRecipients() {
				return nil, fmt.Errorf("channel %q has no recipient, so the rule needs recipients", name)
			}
			continue
		}
		other, err := c.WithRecipients(recipients)
		if err != nil {
			return nil, fmt.Errorf("recipients: %w", err)
		}
		addressed[name] = other
	}
	if len(recipients) > 0 && len(addressed) == 0 {
		return nil, errors.New("recipients are only for email channels, and the rule has none")
	}
	return addressed, nil
}

// Enabled reports whether anything can be sent. The rules can come from the API at any time,
// but the channels only come from the configuration.
func (o Options) Enabled() bool {
	return len(o.Channels) > 0
}

// refuseUnknown reports the settings which are not known. Ignoring a filter set out of the
// spec of its rule would send everything.
func refuseUnknown(settings map[string]any) error {
	if len(settings) == 0 {
		return nil
	}
	return fmt.Errorf("unknown settings %s, the settings of a kind go under spec",
		strings.Join(slices.Sorted(maps.Keys(settings)), ", "))
}

// unknownKind describes a kind missing from kinds.
func unknownKind[T any](kind string, kinds map[string]T) error {
	valid := strings.Join(slices.Sorted(maps.Keys(kinds)), ", ")
	if kind == "" {
		return fmt.Errorf("no kind set, expected one of %s", valid)
	}
	return fmt.Errorf("unknown kind %q, expected one of %s", kind, valid)
}

var (
	// ErrNoChannel is returned when notifications are requested without any channel.
	ErrNoChannel = errors.New("no notification channel configured, set notification.channels")
	// ErrNoRule is returned when notifications are requested without any rule.
	ErrNoRule = errors.New("no notification rule, set notification.rules or add one from the API")
)
