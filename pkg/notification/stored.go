package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/model"
	"github.com/updatecli/udash/pkg/notification/channel"
)

// maxRuleName is the longest name of a rule managed from the API.
const maxRuleName = 100

// ErrConfigRule is returned for the name of a rule of the configuration file, which the API
// must neither change nor hide.
var ErrConfigRule = errors.New("a rule of the configuration file has this name")

// CheckRule reports what is wrong with a rule managed from the API. Its error is meant for
// whoever sent the rule. It does not know the names of the other rules of the API.
func (o Options) CheckRule(r model.NotificationRule) error {
	if r.Name != strings.TrimSpace(r.Name) || r.Name == "" {
		return errors.New("name must be set, without spaces around it")
	}
	if utf8.RuneCountInString(r.Name) > maxRuleName {
		return fmt.Errorf("name must be at most %d characters long", maxRuleName)
	}
	for _, value := range append([]string{r.Name}, r.Recipients...) {
		if strings.ContainsFunc(value, unicode.IsControl) {
			return errors.New("name and recipients must not hold control characters")
		}
	}

	// Postgres cannot store a null character.
	spec, err := json.Marshal(r.Spec)
	if err != nil {
		return fmt.Errorf("spec: %w", err)
	}
	if strings.Contains(string(spec), `\u0000`) {
		return errors.New("spec must not hold null characters")
	}

	_, err = o.buildStored(r)
	return err
}

// buildStored builds a rule managed from the API, unless the configuration file has one with
// the same name.
func (o Options) buildStored(r model.NotificationRule) (rule, error) {
	if slices.ContainsFunc(o.rules, func(c rule) bool { return c.name == r.Name }) {
		return rule{}, ErrConfigRule
	}
	built, err := o.buildRule(RuleOptions{Name: r.Name, Kind: r.Kind, Channels: r.Channels, Recipients: r.Recipients, Spec: r.Spec})
	if err != nil {
		return rule{}, err
	}
	if r.ID != nil {
		built.key = database.NotificationAPIRuleKey(*r.ID)
		built.id = r.ID
	}
	if r.CreatedAt != nil {
		built.createdAt = *r.CreatedAt
	}
	if r.UpdatedAt != nil {
		built.savedAt = *r.UpdatedAt
	}
	return built, nil
}

// withStoredRules returns the options with the API rules added to those of the configuration
// file. Invalid API rules are left out, and the error says what is wrong with each. When the API
// rules cannot be read at all, only the rules of the configuration file are left.
func (o Options) withStoredRules(ctx context.Context) (Options, error) {
	stored, err := database.ListNotificationRules(ctx)
	if err != nil {
		return o, err
	}

	errs := []error{}
	rules := slices.Clone(o.rules)
	for _, r := range stored {
		built, err := o.buildStored(r)
		if err != nil {
			errs = append(errs, fmt.Errorf("rule %q of the API: %w", r.Name, err))
			continue
		}
		rules = append(rules, built)
	}
	o.rules = rules
	return o, errors.Join(errs...)
}

// ListRules returns the rules of the configuration file, then the ones managed from the API.
func (o Options) ListRules(ctx context.Context) ([]model.NotificationRule, error) {
	stored, err := database.ListNotificationRules(ctx)
	if err != nil {
		return nil, err
	}

	rules := make([]model.NotificationRule, 0, len(o.Rules)+len(stored))
	for _, r := range o.Rules {
		listed := model.NotificationRule{
			Source:     model.NotificationSourceConfig,
			Name:       r.Name,
			Kind:       r.Kind,
			Channels:   r.Channels,
			Recipients: r.Recipients,
			Spec:       r.Spec,
		}
		if listed.Recipients == nil {
			listed.Recipients = []string{}
		}
		if listed.Spec == nil {
			listed.Spec = map[string]any{}
		}
		rules = append(rules, listed)
	}
	for _, r := range stored {
		if _, err := o.buildStored(r); err != nil {
			r.Error = err.Error()
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// ListChannels describes the channels, without their settings, which can hold secrets.
func (o Options) ListChannels() []model.NotificationChannel {
	channels := make([]model.NotificationChannel, 0, len(o.Channels))
	for _, c := range o.Channels {
		listed := model.NotificationChannel{Name: c.Name, Kind: c.Kind}
		if a, ok := o.channels[c.Name].(channel.Addressed); ok {
			listed.TakesRecipients, listed.HasRecipients = true, a.HasRecipients()
		}
		channels = append(channels, listed)
	}
	return channels
}
