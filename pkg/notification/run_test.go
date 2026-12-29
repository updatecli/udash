package notification

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/trigger"
	"github.com/updatecli/udash/pkg/notification/trigger/digest"
	"github.com/updatecli/udash/pkg/notification/trigger/pullrequest"
	"github.com/updatecli/udash/test"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

type fakeChannel struct {
	sent []Message
	err  error
}

func (c *fakeChannel) Send(_ context.Context, m Message) error {
	if c.err != nil {
		return c.err
	}
	c.sent = append(c.sent, m)
	return nil
}

// smallChannel only accepts messages about limit items.
type smallChannel struct {
	fakeChannel
	limit int
}

func (c *smallChannel) Fits(m Message) bool {
	return len(strings.Split(m.Subject, ",")) <= c.limit
}

type channelFunc func(context.Context, Message) error

func (f channelFunc) Send(ctx context.Context, m Message) error { return f(ctx, m) }

type fakeTrigger struct {
	keys  []string
	muted []string
	err   error
	empty bool
}

func (f *fakeTrigger) Items(context.Context, time.Time) ([]Item, error) {
	items := []Item{}
	for _, k := range f.keys {
		items = append(items, Item{Key: k})
	}
	for _, k := range f.muted {
		items = append(items, Item{Key: k, Muted: true})
	}
	return items, f.err
}

func (f *fakeTrigger) Message(_ context.Context, items []Item, _ time.Time) (*Message, error) {
	if f.empty {
		return nil, nil
	}
	return &Message{Subject: strings.Join(itemKeys(items), ",")}, nil
}

func subjects(c *fakeChannel) []string {
	s := []string{}
	for _, m := range c.sent {
		s = append(s, m.Subject)
	}
	return s
}

func TestBatchSize(t *testing.T) {
	batch := func(attempts ...int) int {
		items := []pendingItem{}
		for _, a := range attempts {
			items = append(items, pendingItem{attempts: a})
		}
		return batchSize(items)
	}
	assert.Equal(t, 0, batch())
	assert.Equal(t, 20, batch(make([]int, 30)...))
	assert.Equal(t, 5, batch(2, 2, 2, 2, 2, 2))
	assert.Equal(t, 1, batch(9, 9, 9))
	assert.Equal(t, 2, batch(0, 0, 1, 1), "the new ones do not wait for one which failed")
}

func TestEvaluate(t *testing.T) {
	ctx := context.Background()
	container, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)
	dbURL, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	now := time.Now()
	clock := func() time.Time { return now }

	type fixture struct {
		a, b    *fakeChannel
		trigger *fakeTrigger
		o       Options
	}
	setup := func(t *testing.T, keys ...string) *fixture {
		t.Helper()
		_, err := database.DB.Exec(ctx, "TRUNCATE notification_rules, notification_deliveries, pipelineReports, labels")
		require.NoError(t, err)
		f := &fixture{a: &fakeChannel{}, b: &fakeChannel{}, trigger: &fakeTrigger{keys: keys}}
		f.o = Options{
			Rules:    []RuleOptions{{}},
			channels: map[string]Channel{"a": f.a, "b": f.b},
			rules:    []rule{{name: "r", kind: "fake", channels: []string{"a", "b"}, hash: "1", trigger: f.trigger}},
		}
		return f
	}
	run := func(t *testing.T, f *fixture) Result {
		t.Helper()
		r, err := evaluate(ctx, f.o, clock)
		require.NoError(t, err)
		return r
	}

	t.Run("skips the backlog then sends each new item once", func(t *testing.T) {
		f := setup(t, "old")
		assert.Equal(t, Result{Skipped: 1}, run(t, f))

		f.trigger.keys = []string{"old", "new1", "new2"}
		assert.Equal(t, Result{Sent: 2}, run(t, f))
		assert.Equal(t, Result{}, run(t, f))
		assert.Equal(t, []string{"new1,new2"}, subjects(f.a))
		assert.Equal(t, []string{"new1,new2"}, subjects(f.b))
		assert.Equal(t, "r", f.a.sent[0].Rule)
		assert.Equal(t, "fake", f.a.sent[0].Kind)
	})

	t.Run("a failing channel is retried alone, later and later", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.b.err = errors.New("down")

		start := now
		t.Cleanup(func() { now = start })

		r, err := evaluate(ctx, f.o, clock)
		require.ErrorContains(t, err, `rule "r": channel "b": down`)
		assert.Equal(t, Result{Sent: 1, Failed: 1}, r)

		now = start.Add(minRetryDelay - time.Second)
		assert.Equal(t, Result{}, run(t, f), "too early")

		now = start.Add(minRetryDelay + time.Second)
		_, err = evaluate(ctx, f.o, clock)
		require.Error(t, err)

		now = now.Add(minRetryDelay + time.Second)
		assert.Equal(t, Result{}, run(t, f), "the delay doubled")

		f.b.err = nil
		now = now.Add(minRetryDelay)
		assert.Equal(t, Result{Sent: 1}, run(t, f))
		assert.Equal(t, []string{"x"}, subjects(f.a))
		assert.Equal(t, []string{"x"}, subjects(f.b))
	})

	t.Run("an item a channel refuses does not hold back the others", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.o.channels["b"] = channelFunc(func(ctx context.Context, m Message) error {
			if strings.Contains(m.Subject, "bad") {
				return errors.New("400")
			}
			return f.b.Send(ctx, m)
		})
		want := []string{}
		for i := range trigger.MaxListed - 1 {
			want = append(want, fmt.Sprint(i))
		}
		f.trigger.keys = append([]string{"bad"}, want...)

		start := now
		t.Cleanup(func() { now = start })
		for range 2 * maxAttempts {
			_, _ = evaluate(ctx, f.o, clock)
			now = now.Add(maxRetryDelay + time.Second)
		}
		assert.Len(t, f.a.sent, 1, "the other channel gets a single message")
		assert.ElementsMatch(t, want, strings.Split(strings.Join(subjects(f.b), ","), ","), "each one once")
		assert.Equal(t, Result{}, run(t, f), "the refused one is given up on")
	})

	t.Run("a refused item does not hold back the others with a long interval either", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.o.channels["b"] = channelFunc(func(ctx context.Context, m Message) error {
			if strings.Contains(m.Subject, "bad") {
				return errors.New("400")
			}
			return f.b.Send(ctx, m)
		})
		start := now
		t.Cleanup(func() { now = start })

		f.trigger.keys = []string{"bad", "good"}
		for range 6 {
			_, _ = evaluate(ctx, f.o, clock)
			now = now.Add(24 * time.Hour)
		}
		assert.Equal(t, []string{"good"}, subjects(f.b))

		f.trigger.keys = []string{"bad", "good", "new"}
		_, _ = evaluate(ctx, f.o, clock)
		assert.Equal(t, []string{"good", "new"}, subjects(f.b), "a new one is sent at once")
	})

	t.Run("a rule run once a week is remembered", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		start := now
		t.Cleanup(func() { now = start })
		now = now.Add(7*24*time.Hour + time.Minute)
		f.trigger.keys = []string{"x"}
		assert.Equal(t, Result{Sent: 2}, run(t, f))
	})

	t.Run("gives up after too many attempts", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.a.err, f.b.err = errors.New("down"), errors.New("down")

		start := now
		t.Cleanup(func() { now = start })
		for range maxAttempts {
			_, err := evaluate(ctx, f.o, clock)
			require.Error(t, err)
			now = now.Add(maxRetryDelay + time.Second)
		}
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("what no longer matches is not retried", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"merged"}
		f.a.err, f.b.err = errors.New("down"), errors.New("down")
		_, err := evaluate(ctx, f.o, clock)
		require.Error(t, err)

		start := now
		t.Cleanup(func() { now = start })
		now = now.Add(time.Hour)
		f.a.err, f.b.err, f.trigger.keys = nil, nil, nil
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("a changed rule, or one left aside for long, skips what it matches", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.o.rules[0].hash = "2"
		assert.Equal(t, Result{Skipped: 1}, run(t, f))

		other := f.o
		other.rules = []rule{{name: "other", hash: "1", channels: []string{"a"}, trigger: &fakeTrigger{}}}
		_, err := evaluate(ctx, other, clock)
		require.NoError(t, err)
		start := now
		t.Cleanup(func() { now = start })
		now = now.Add(time.Hour)
		f.trigger.keys = []string{"x", "y"}
		assert.Equal(t, Result{Sent: 2}, run(t, f), "another configuration does not make the rule new")

		now = now.Add(ruleMemory + time.Hour)
		f.trigger.keys = []string{"x", "y", "z"}
		assert.Equal(t, Result{Skipped: 3}, run(t, f))
		assert.Equal(t, []string{"y"}, subjects(f.a))
	})

	t.Run("a failing rule does not stop the others", func(t *testing.T) {
		f := setup(t)
		f.o.rules = append([]rule{{name: "broken", hash: "1", channels: []string{"a"}, trigger: &fakeTrigger{err: errors.New("broken")}}}, f.o.rules...)
		_, err := evaluate(ctx, f.o, clock)
		require.ErrorContains(t, err, "broken")
		f.trigger.keys = []string{"x"}
		r, err := evaluate(ctx, f.o, clock)
		require.Error(t, err)
		assert.Equal(t, 2, r.Sent)
	})

	t.Run("an empty message is not sent, nor tried again", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys, f.trigger.empty = []string{"x"}, true
		assert.Equal(t, Result{}, run(t, f))
		f.trigger.empty = false
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("a muted item is never sent", func(t *testing.T) {
		f := setup(t)
		f.trigger.muted = []string{"before"}
		assert.Equal(t, Result{}, run(t, f))
		f.trigger.muted = []string{"before", "after"}
		assert.Equal(t, Result{}, run(t, f))
		f.trigger.keys, f.trigger.muted = f.trigger.muted, nil
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("muting stops the next attempts", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.a.err, f.b.err = errors.New("down"), errors.New("down")
		_, err := evaluate(ctx, f.o, clock)
		require.Error(t, err)

		start := now
		t.Cleanup(func() { now = start })
		now = now.Add(time.Hour)
		f.a.err, f.b.err = nil, nil
		f.trigger.keys, f.trigger.muted = nil, []string{"x"}
		assert.Equal(t, Result{}, run(t, f))
		f.trigger.keys, f.trigger.muted = []string{"x"}, nil
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("a rule left aside for long forgets what was waiting", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.a.err, f.b.err = errors.New("down"), errors.New("down")
		_, err := evaluate(ctx, f.o, clock)
		require.Error(t, err)
		f.a.err, f.b.err = nil, nil

		start := now
		t.Cleanup(func() { now = start })
		now = now.Add(ruleMemory + time.Hour)
		assert.Equal(t, Result{Skipped: 1}, run(t, f))
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("a rule changed while running keeps what is waiting", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.a.err, f.b.err = errors.New("down"), errors.New("down")
		_, err := evaluate(ctx, f.o, clock)
		require.Error(t, err)
		f.a.err, f.b.err = nil, nil

		start := now
		t.Cleanup(func() { now = start })
		now = now.Add(time.Hour)
		f.o.rules[0].hash = "2"
		f.trigger.keys = []string{"x", "known"}

		// The preview follows the actual time.
		_, err = database.DB.Exec(ctx, "UPDATE notification_deliveries SET next_attempt_at = created_at - interval '1 hour'")
		require.NoError(t, err)
		preview := strings.Builder{}
		require.NoError(t, Preview(ctx, f.o, &preview))
		assert.Contains(t, preview.String(), "1 item it already matches would not be sent")
		assert.Contains(t, preview.String(), `would send to "a"`)
		assert.NotContains(t, preview.String(), "known")

		assert.Equal(t, Result{Skipped: 1, Sent: 2}, run(t, f))
		assert.Equal(t, []string{"x"}, subjects(f.a))
	})

	t.Run("names every item, in as many messages as it takes", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		small := &smallChannel{limit: 3}
		f.o.channels["b"] = small
		for i := range trigger.MaxListed + 5 {
			f.trigger.keys = append(f.trigger.keys, fmt.Sprint(i))
		}
		run(t, f)
		assert.Len(t, f.a.sent, 2)
		assert.Equal(t, strings.Join(f.trigger.keys, ","), strings.Join(subjects(f.a), ","))
		assert.Equal(t, strings.Join(f.trigger.keys, ","), strings.Join(subjects(&small.fakeChannel), ","))
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("a message being sent when the server stops is recorded", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		stopping, stop := context.WithCancel(ctx)
		f.o.channels["a"] = channelFunc(func(sendCtx context.Context, m Message) error {
			stop()
			time.Sleep(50 * time.Millisecond)
			if sendCtx.Err() != nil {
				return sendCtx.Err()
			}
			return f.a.Send(sendCtx, m)
		})
		_, err := evaluate(stopping, f.o, clock)
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, f.b.sent, "nothing else is sent")

		assert.Equal(t, Result{Sent: 1}, run(t, f))
		assert.Equal(t, []string{"x"}, subjects(f.a))
		assert.Equal(t, []string{"x"}, subjects(f.b))
	})

	t.Run("records a failure whatever the server answers", func(t *testing.T) {
		f := setup(t)
		run(t, f)
		f.trigger.keys = []string{"x"}
		f.a.err = errors.New("502 caf\xe9\x00")
		_, err := evaluate(ctx, f.o, clock)
		require.Error(t, err)
		deliveries, err := database.ListNotificationDeliveries(ctx, "r", []string{"x"})
		require.NoError(t, err)
		require.Len(t, deliveries, 2)
		assert.Equal(t, 1, deliveries[0].Attempts+deliveries[1].Attempts)
	})

	t.Run("only one instance notifies at a time", func(t *testing.T) {
		f := setup(t)
		unlock, err := database.LockNotifications(ctx)
		require.NoError(t, err)
		_, err = evaluate(ctx, f.o, clock)
		require.ErrorIs(t, err, database.ErrNotificationLocked)
		unlock()
		run(t, f)
	})

	publish := func(t *testing.T, name, link string, labels map[string]string, pipelineResult string) {
		t.Helper()
		_, err := database.InsertReport(ctx, reports.Report{
			ID: name, Name: name, PipelineID: name, Result: pipelineResult, Labels: labels,
			Actions: map[string]*reports.Action{"default": {Title: "Bump " + name, Link: link}},
		}, database.Publisher{})
		require.NoError(t, err)
	}

	t.Run("tells about the pull requests of the matching pipelines", func(t *testing.T) {
		f := setup(t)
		trigger, err := pullrequest.New(map[string]any{"labels": []any{"Priority=critical"}}, trigger.Context{})
		require.NoError(t, err)
		f.o.rules[0].trigger = trigger

		assert.Equal(t, Result{}, run(t, f), "a label no report carries matches nothing")

		critical := map[string]string{"Priority": "critical"}
		publish(t, "one", "https://example.com/pull/1", critical, result.ATTENTION)
		publish(t, "two", "https://example.com/pull/2", map[string]string{"Priority": "low"}, result.ATTENTION)
		publish(t, "three", "", critical, result.SUCCESS)

		preview := strings.Builder{}
		require.NoError(t, Preview(ctx, f.o, &preview))
		assert.Contains(t, preview.String(), "https://example.com/pull/1")
		assert.Empty(t, f.a.sent, "a preview sends nothing")

		assert.Equal(t, Result{Sent: 2}, run(t, f))
		publish(t, "one", "https://example.com/pull/1", critical, result.SUCCESS)
		assert.Equal(t, Result{}, run(t, f), "the same pull request reported again is not news")
		assert.Equal(t, []string{"Udash: open pull request: Bump one"}, subjects(f.a))
	})

	t.Run("a pull request of a pipeline which seldom runs is not news to a new rule", func(t *testing.T) {
		f := setup(t)
		opened, err := pullrequest.New(nil, trigger.Context{})
		require.NoError(t, err)
		f.o.rules[0].trigger = opened

		const open, acknowledged = "https://example.com/pull/open", "https://example.com/pull/acknowledged"
		publish(t, "monthly", open, nil, result.ATTENTION)
		publish(t, "handled", acknowledged, nil, result.ATTENTION)
		require.NoError(t, database.AcknowledgeAction(ctx, acknowledged, time.Now().Add(time.Hour), result.ATTENTION, ""))
		_, err = database.DB.Exec(ctx, "UPDATE pipelineReports SET updated_at = updated_at - interval '30 days'")
		require.NoError(t, err)

		preview := strings.Builder{}
		require.NoError(t, Preview(ctx, f.o, &preview))
		assert.Contains(t, preview.String(), ": 1 item it already matches")
		assert.Equal(t, Result{Skipped: 1}, run(t, f))

		require.NoError(t, database.UnacknowledgeAction(ctx, acknowledged))
		publish(t, "monthly", open, nil, result.ATTENTION)
		publish(t, "handled", acknowledged, nil, result.ATTENTION)
		assert.Equal(t, Result{}, run(t, f))

		publish(t, "new", "https://example.com/pull/new", nil, result.ATTENTION)
		assert.Equal(t, Result{Sent: 2}, run(t, f))
	})

	t.Run("an acknowledged pull request is not announced later", func(t *testing.T) {
		f := setup(t)
		trigger, err := pullrequest.New(nil, trigger.Context{})
		require.NoError(t, err)
		f.o.rules[0].trigger = trigger

		const link = "https://example.com/pull/9"
		publish(t, "nine", link, nil, result.ATTENTION)
		require.NoError(t, database.AcknowledgeAction(ctx, link, time.Now().Add(time.Hour), result.ATTENTION, ""))
		assert.Equal(t, Result{}, run(t, f))
		require.NoError(t, database.UnacknowledgeAction(ctx, link))
		assert.Equal(t, Result{}, run(t, f))
		assert.Empty(t, f.a.sent)
	})

	t.Run("an acknowledgement holds whatever the pipelines a rule selects", func(t *testing.T) {
		f := setup(t)
		opened, err := pullrequest.New(map[string]any{"labels": []any{"priority=critical"}}, trigger.Context{})
		require.NoError(t, err)
		f.o.rules[0].trigger = opened
		run(t, f)

		// The rule only sees the pipeline with the better result.
		const link = "https://example.com/pull/shared"
		publish(t, "critical", link, map[string]string{"priority": "critical"}, result.ATTENTION)
		publish(t, "other", link, map[string]string{"priority": "low"}, result.FAILURE)
		require.NoError(t, database.AcknowledgeAction(ctx, link, time.Now().Add(time.Hour), result.FAILURE, ""))
		assert.Equal(t, Result{}, run(t, f))

		weekly, err := digest.New(map[string]any{"schedule": "0 9 * * 1", "labels": []any{"priority=critical"}}, trigger.Context{})
		require.NoError(t, err)
		m, err := weekly.Message(ctx, nil, now)
		require.NoError(t, err)
		assert.Nil(t, m, "nothing to list")

		require.NoError(t, database.UnacknowledgeAction(ctx, link))
		assert.Equal(t, Result{}, run(t, f))
		m, err = weekly.Message(ctx, nil, now)
		require.NoError(t, err)
		assert.Contains(t, m.Text, link)
	})

	t.Run("works with a single database connection", func(t *testing.T) {
		f := setup(t)
		pool := database.DB
		require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL + "&pool_max_conns=1"}))
		t.Cleanup(func() {
			database.DB.Close()
			database.DB = pool
		})

		limited, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		f.trigger.keys = []string{"x"}
		r, err := evaluate(limited, f.o, clock)
		require.NoError(t, err)
		assert.Equal(t, Result{Skipped: 1}, r)
	})

	t.Run("a very long url does not stop the rule", func(t *testing.T) {
		f := setup(t)
		trigger, err := pullrequest.New(nil, trigger.Context{})
		require.NoError(t, err)
		f.o.rules[0].trigger = trigger
		run(t, f)

		// Random, since postgres compresses what it indexes.
		random := make([]byte, 5000)
		_, _ = rand.Read(random)
		publish(t, "long", "https://example.com/"+hex.EncodeToString(random), nil, result.ATTENTION)
		assert.Equal(t, Result{Sent: 2}, run(t, f))
		assert.Equal(t, Result{}, run(t, f))
	})

	t.Run("sends a digest once per scheduled time", func(t *testing.T) {
		f := setup(t)
		trigger, err := digest.New(map[string]any{"schedule": "0 9 * * *"}, trigger.Context{BaseURL: "https://udash.example.com"})
		require.NoError(t, err)
		f.o.rules[0].trigger = trigger

		start := now
		t.Cleanup(func() { now = start })

		assert.Equal(t, Result{Skipped: 1}, run(t, f))
		now = now.Add(24 * time.Hour)
		assert.Equal(t, Result{}, run(t, f), "an empty digest is not sent")

		publish(t, "one", "https://example.com/pull/1", nil, result.ATTENTION)
		publish(t, "broken", "", nil, result.FAILURE)
		// Three days at once, as after the server was down.
		now = now.Add(72 * time.Hour)
		assert.Equal(t, Result{Sent: 2}, run(t, f))
		assert.Equal(t, Result{}, run(t, f))
		assert.Equal(t, []string{"Udash digest: 1 open pull request, 1 failing pipeline"}, subjects(f.a))
		assert.Contains(t, f.a.sent[0].Text, "- Bump one\n  https://example.com/pull/1\n")
		assert.Contains(t, f.a.sent[0].Text, "- broken\n  Report: https://udash.example.com/pipeline/reports/")
	})
}
