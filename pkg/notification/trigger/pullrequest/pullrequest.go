// Package pullrequest tells about every open pull request once.
package pullrequest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
	"github.com/updatecli/udash/pkg/notification/trigger"
)

// Spec holds the settings of the rule.
type Spec struct {
	// Labels lists the pipeline labels, as "key=value" or "key", which must all match.
	Labels []string
	// Repositories keeps the pipelines targeting any of these repository urls.
	Repositories []string
	// Results keeps the pull requests with a pipeline whose latest result is one of them.
	Results []string
}

// Trigger tells about every pull request once, the first time it matches. That is when it
// opens, or later when its pipeline gets one of the labels or results.
type Trigger struct {
	trigger.Context
	labels       map[string]string
	repositories []string
	results      []string
}

// Data is the data of the messages of a Trigger.
type Data struct {
	PullRequests []database.OpenActionData `json:"pull_requests"`
}

var (
	_ trigger.Trigger    = (*Trigger)(nil)
	_ trigger.Backlogger = (*Trigger)(nil)
)

// New builds a trigger from its spec.
func New(raw map[string]any, c trigger.Context) (trigger.Trigger, error) {
	settings := Spec{}
	if err := spec.Decode(raw, &settings); err != nil {
		return nil, err
	}

	labels, err := trigger.ParseLabels(settings.Labels)
	if err != nil {
		return nil, err
	}

	repositories, err := trigger.ParseRepositories(settings.Repositories)
	if err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}

	for _, result := range settings.Results {
		if !slices.Contains(database.ActionResults, result) {
			return nil, fmt.Errorf("unknown result %q, expected any of %s", result, strings.Join(database.ActionResults, " "))
		}
	}

	return &Trigger{
		Context:      c,
		labels:       labels,
		repositories: repositories,
		results:      settings.Results,
	}, nil
}

func (t *Trigger) Settings() any {
	return struct {
		Labels       map[string]string `json:",omitempty"`
		Repositories []string          `json:",omitempty"`
		Results      []string          `json:",omitempty"`
	}{t.labels, slices.Sorted(slices.Values(t.repositories)), slices.Sorted(slices.Values(t.results))}
}

// Items lists the pull requests of the last days.
func (t *Trigger) Items(ctx context.Context, _ time.Time) ([]trigger.Item, error) {
	return t.search(ctx, trigger.SearchDays)
}

// Backlog lists the pull requests of every report.
func (t *Trigger) Backlog(ctx context.Context) ([]trigger.Item, error) {
	return t.search(ctx, 0)
}

func (t *Trigger) search(ctx context.Context, days int) ([]trigger.Item, error) {
	open, acknowledged, err := trigger.SearchPullRequests(database.SearchOpenActionsParams{
		Ctx:          ctx,
		Labels:       t.labels,
		Repositories: t.repositories,
		Results:      t.results,
	}, days)
	if err != nil {
		return nil, err
	}

	items := make([]trigger.Item, 0, len(open)+len(acknowledged))
	for _, a := range open {
		items = append(items, trigger.Item{Key: database.NotificationURLKey(a.URL), Data: a})
	}
	// Somebody already looked at the acknowledged ones. They are muted rather than left
	// out, otherwise they would be told about once the acknowledgement ends.
	for _, a := range acknowledged {
		items = append(items, trigger.Item{Key: database.NotificationURLKey(a.URL), Data: a, Muted: true})
	}
	return items, nil
}

func (t *Trigger) Message(_ context.Context, items []trigger.Item, _ time.Time) (*channel.Message, error) {
	actions := make([]database.OpenActionData, 0, len(items))
	for _, item := range items {
		a, ok := item.Data.(database.OpenActionData)
		if !ok {
			return nil, fmt.Errorf("unexpected pull request data %T", item.Data)
		}
		actions = append(actions, trigger.WithoutCredentials(a))
	}

	// It does not tell they just opened, which can be long ago, see Trigger.
	subject := "Udash: " + text.Plural(len(actions), "open pull request")
	if len(actions) == 1 {
		subject = "Udash: open pull request"
	}
	if len(t.results) > 0 {
		subject += " with result " + strings.Join(t.results, " or ")
	}
	if len(actions) == 1 {
		subject += ": " + trigger.PullRequestTitle(actions[0])
	}

	body := strings.Builder{}
	t.WritePullRequests(&body, actions, len(actions))

	return &channel.Message{Subject: subject, Text: body.String(), Data: Data{PullRequests: actions}}, nil
}
