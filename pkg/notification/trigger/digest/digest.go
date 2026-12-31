// Package digest lists the open pull requests and the failing pipelines on a schedule.
package digest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
	"github.com/updatecli/udash/pkg/notification/text"
	"github.com/updatecli/udash/pkg/notification/trigger"
	"github.com/updatecli/updatecli/pkg/core/result"
)

// maxScheduleLookback is how far back the last scheduled time is looked for. It covers a
// schedule on February 29.
const maxScheduleLookback = 9 * 366 * 24 * time.Hour

// Spec holds the settings of the rule.
type Spec struct {
	// Schedule is when to send the digest, as a cron expression such as "0 9 * * 1".
	Schedule string
	// Timezone is the one the schedule is read in, such as "Europe/Brussels".
	Timezone string
	// Labels lists the pipeline labels, as "key=value" or "key", which must all match.
	Labels []string
	// Repositories keeps the pipelines targeting any of these repository urls.
	Repositories []string
	// SendEmpty sends the digest even with nothing to list.
	SendEmpty bool
}

// Trigger lists the open pull requests and the failing pipelines on a schedule.
type Trigger struct {
	trigger.Context
	schedule cron.Schedule
	// expression is the schedule as configured, with single spaces.
	expression   string
	location     *time.Location
	labels       map[string]string
	repositories []string
	sendEmpty    bool
}

// Pipeline is a failing pipeline in the data of a digest.
type Pipeline struct {
	// ID is the id of the latest report of the pipeline.
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Data is the data of the messages of a Trigger. The lists are cut short, the
// totals are not.
type Data struct {
	PullRequests          []database.OpenActionData `json:"pull_requests"`
	TotalPullRequests     int                       `json:"total_pull_requests"`
	FailingPipelines      []Pipeline                `json:"failing_pipelines"`
	TotalFailingPipelines int                       `json:"total_failing_pipelines"`
}

var _ trigger.Trigger = (*Trigger)(nil)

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

	location, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		return nil, fmt.Errorf("timezone: %w", err)
	}

	schedule, err := parseSchedule(settings.Schedule)
	if err != nil {
		return nil, err
	}

	return &Trigger{
		Context:      c,
		schedule:     schedule,
		expression:   strings.Join(strings.Fields(settings.Schedule), " "),
		location:     location,
		labels:       labels,
		repositories: repositories,
		sendEmpty:    settings.SendEmpty,
	}, nil
}

func parseSchedule(expression string) (cron.Schedule, error) {
	if expression == "" {
		return nil, errors.New("schedule is required, such as \"0 9 * * 1\" for every monday at 9:00")
	}
	if strings.Contains(expression, "TZ=") {
		return nil, errors.New("schedule must not hold a timezone, set timezone instead")
	}
	// "@every 24h" counts from whenever it is asked, so it has no fixed time to send at.
	if strings.HasPrefix(expression, "@every") {
		return nil, errors.New("schedule does not support @every, use a cron expression such as \"0 9 * * *\"")
	}

	schedule, err := cron.ParseStandard(expression)
	if err != nil {
		return nil, fmt.Errorf("schedule %q: %w", expression, err)
	}
	if schedule.Next(time.Now()).IsZero() {
		return nil, fmt.Errorf("schedule %q never happens", expression)
	}
	return schedule, nil
}

// lastScheduled returns the last time schedule happened, now included, or a zero time.
// It looks further and further back, to only walk through a few times of the schedule.
func lastScheduled(schedule cron.Schedule, now time.Time) time.Time {
	for lookback := time.Hour; lookback <= 2*maxScheduleLookback; lookback *= 2 {
		last := time.Time{}
		for t := schedule.Next(now.Add(-lookback)); !t.IsZero() && !t.After(now); t = schedule.Next(t) {
			last = t
		}
		if !last.IsZero() {
			return last
		}
	}
	return time.Time{}
}

func (t *Trigger) Settings() any {
	return struct {
		Schedule     string
		Timezone     string
		Labels       map[string]string `json:",omitempty"`
		Repositories []string          `json:",omitempty"`
		SendEmpty    bool
	}{t.expression, t.location.String(), t.labels, slices.Sorted(slices.Values(t.repositories)), t.sendEmpty}
}

// Items returns the last scheduled time, so that a digest missed while the server was down
// is sent once it is back, and only the last one.
func (t *Trigger) Items(_ context.Context, now time.Time) ([]trigger.Item, error) {
	// The local time without its offset, so that a time repeated when daylight saving ends
	// is a single one.
	const layout = "2006-01-02T15:04"
	now = now.In(t.location)
	key := ""
	if last := lastScheduled(t.schedule, now); !last.IsZero() {
		key = last.Format(layout)
	}

	// The schedule skips the times which do not exist when daylight saving starts. Reading
	// the local time as if it were UTC, where they all exist, finds them once they passed.
	// Alone, it would go back to an earlier time when an hour is repeated.
	wall := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), now.Second(), 0, time.UTC)
	if last := lastScheduled(t.schedule, wall); !last.IsZero() {
		key = max(key, last.Format(layout))
	}

	if key == "" {
		return nil, nil
	}
	due, err := time.ParseInLocation(layout, key, t.location)
	if err != nil {
		return nil, err
	}
	if first := due.Add(-time.Hour); first.Format(layout) == key {
		// The digest is due the first of the two times when daylight saving ends.
		due = first
	} else if local := due.Format(layout); local != key {
		// The time does not exist when daylight saving starts: the digest is due when the
		// clock jumps over it, which is right after or right before the time Go picked.
		start, end := due.ZoneBounds()
		if local < key {
			due = end
		} else {
			due = start
		}
	}
	// The same local time in another timezone is another digest.
	return []trigger.Item{{Key: key + " " + t.location.String(), Due: due}}, nil
}

func (t *Trigger) Message(ctx context.Context, _ []trigger.Item, now time.Time) (*channel.Message, error) {
	actions, _, err := trigger.SearchPullRequests(database.SearchOpenActionsParams{
		Ctx:          ctx,
		Labels:       t.labels,
		Repositories: t.repositories,
	}, trigger.SearchDays)
	if err != nil {
		return nil, err
	}
	totalActions := len(actions)
	actions = actions[:min(totalActions, trigger.MaxListed)]
	for i := range actions {
		actions[i] = trigger.WithoutCredentials(actions[i])
	}

	reports, totalReports, err := database.SearchLatestReports(database.SearchLatestReportsParams{
		Ctx:          ctx,
		Options:      database.ReportSearchOptions{Days: trigger.SearchDays},
		Labels:       t.labels,
		Repositories: t.repositories,
		Results:      []string{result.FAILURE},
		Latest:       true,
		Limit:        trigger.MaxListed,
	})
	if err != nil && !errors.Is(err, database.ErrLabelNotFound) {
		return nil, fmt.Errorf("searching failing pipelines: %w", err)
	}

	failing := make([]Pipeline, 0, len(reports))
	for _, r := range reports {
		failing = append(failing, Pipeline{ID: r.ID, Name: r.Name})
	}

	if totalActions == 0 && totalReports == 0 && !t.sendEmpty {
		return nil, nil
	}

	return t.render(actions, totalActions, failing, totalReports, now), nil
}

func (t *Trigger) render(actions []database.OpenActionData, totalActions int, failing []Pipeline, totalFailing int, now time.Time) *channel.Message {
	body := strings.Builder{}
	fmt.Fprintf(&body, "Updates seen over the last %d days, as of %s.\n",
		trigger.SearchDays, now.In(t.location).Format("2006-01-02 15:04 MST"))

	fmt.Fprintf(&body, "\n%s:\n", text.Plural(totalActions, "open pull request"))
	t.WritePullRequests(&body, actions, totalActions)

	fmt.Fprintf(&body, "\n%s:\n", text.Plural(totalFailing, "failing pipeline"))
	for _, p := range failing {
		fmt.Fprintf(&body, "- %s\n", text.SingleLine(p.Name))
		if link := t.ReportURL(p.ID); link != "" {
			fmt.Fprintf(&body, "  Report: %s\n", link)
		}
	}
	trigger.WriteMore(&body, len(failing), totalFailing)

	if t.BaseURL != "" {
		fmt.Fprintf(&body, "\n%s\n", t.BaseURL)
	}

	return &channel.Message{
		Subject: fmt.Sprintf("Udash digest: %s, %s",
			text.Plural(totalActions, "open pull request"), text.Plural(totalFailing, "failing pipeline")),
		Text: body.String(),
		Data: Data{
			PullRequests:          actions,
			TotalPullRequests:     totalActions,
			FailingPipelines:      failing,
			TotalFailingPipelines: totalFailing,
		},
	}
}
