package notification

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/model"
	"github.com/updatecli/udash/test"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

// smtpServer accepts messages, and returns its address and what each one got: its recipients
// and its content.
func smtpServer(t *testing.T) (string, <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan string, 10)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			got <- serveSMTP(conn)
		}
	}()
	return l.Addr().String(), got
}

func serveSMTP(conn net.Conn) string {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	reply := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
	reply("220 test")
	got, inData := strings.Builder{}, false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return got.String()
		}
		switch {
		case inData && line == ".\r\n":
			inData = false
			reply("250 ok")
		case inData:
			got.WriteString(line)
		case strings.HasPrefix(line, "RCPT"):
			got.WriteString(line)
			reply("250 ok")
		case strings.HasPrefix(line, "DATA"):
			inData = true
			reply("354 go")
		case strings.HasPrefix(line, "QUIT"):
			reply("221 bye")
			return got.String()
		default:
			reply("250 ok")
		}
	}
}

func TestStoredRules(t *testing.T) {
	ctx := context.Background()
	container, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)
	dbURL, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	setup := func(t *testing.T, rules ...RuleOptions) (Options, <-chan string) {
		t.Helper()
		_, err := database.DB.Exec(ctx, "TRUNCATE notification_rules, notification_deliveries, notification_api_rules, pipelineReports, labels")
		require.NoError(t, err)
		address, got := smtpServer(t)
		o := Options{
			Channels: []ChannelOptions{
				{Name: "mail", Kind: "email", Spec: map[string]any{"host": address, "from": "udash@example.com", "to": []any{"default@example.com"}}},
				{Name: "bare", Kind: "email", Spec: map[string]any{"host": address, "from": "udash@example.com"}},
			},
			Rules: rules,
		}
		require.NoError(t, o.Init())
		return o, got
	}
	publish := func(t *testing.T, name, team string) {
		t.Helper()
		_, err := database.InsertReport(ctx, reports.Report{
			ID: name, Name: name, PipelineID: name, Result: result.ATTENTION, Labels: map[string]string{"team": team},
			Actions: map[string]*reports.Action{"default": {Title: "Bump " + name, Link: "https://example.com/pull/" + name}},
		}, database.Publisher{})
		require.NoError(t, err)
	}
	payments := model.NotificationRule{
		Name: "payments", Kind: "pullrequest", Channels: []string{"bare"},
		Recipients: []string{"team@example.com"}, Spec: map[string]any{"labels": []any{"team=payments"}},
	}
	create := func(t *testing.T, o Options, r model.NotificationRule) *model.NotificationRule {
		t.Helper()
		require.NoError(t, o.CheckRule(r))
		created, err := database.InsertNotificationRule(ctx, r)
		require.NoError(t, err)
		return created
	}
	run := func(t *testing.T, o Options) Result {
		t.Helper()
		r, err := RunOnce(ctx, o)
		require.NoError(t, err)
		return r
	}

	t.Run("emails the recipients of a rule created while running", func(t *testing.T) {
		o, got := setup(t)
		_, err := RunOnce(ctx, o)
		require.ErrorIs(t, err, ErrNoRule)

		publish(t, "before", "payments")
		created := create(t, o, payments)
		assert.Equal(t, Result{Skipped: 1}, run(t, o))

		publish(t, "new", "payments")
		publish(t, "other", "billing")
		assert.Equal(t, Result{Sent: 1}, run(t, o))
		mail := <-got
		assert.Contains(t, mail, "RCPT TO:<team@example.com>")
		assert.NotContains(t, mail, "default@example.com")
		assert.Contains(t, mail, "https://example.com/pull/new")
		assert.NotContains(t, mail, "https://example.com/pull/other")

		// Another name does not make it another rule.
		renamed := payments
		renamed.Name = "renamed"
		_, err = database.UpdateNotificationRule(ctx, *created.ID, renamed)
		require.NoError(t, err)
		publish(t, "third", "payments")
		assert.Equal(t, Result{Sent: 1}, run(t, o))
		assert.Contains(t, <-got, "https://example.com/pull/third")

		require.NoError(t, database.DeleteNotificationRule(ctx, *created.ID))
		_, err = RunOnce(ctx, o)
		require.ErrorIs(t, err, ErrNoRule)
		left := 0
		require.NoError(t, database.DB.QueryRow(ctx,
			"SELECT (SELECT count(*) FROM notification_rules) + (SELECT count(*) FROM notification_deliveries)").Scan(&left))
		assert.Zero(t, left)
		require.ErrorIs(t, database.DeleteNotificationRule(ctx, *created.ID), database.ErrNotificationRuleNotFound)
	})

	t.Run("a rule of the API leaves the configuration alone", func(t *testing.T) {
		o, got := setup(t, RuleOptions{Name: "everything", Kind: "pullrequest", Channels: []string{"mail"}})
		shared := payments
		shared.Channels = []string{"mail"}
		create(t, o, shared)
		run(t, o)

		publish(t, "new", "payments")
		assert.Equal(t, Result{Sent: 2}, run(t, o))
		fromConfig, fromAPI := <-got, <-got
		assert.Contains(t, fromConfig, "RCPT TO:<default@example.com>")
		assert.NotContains(t, fromConfig, "team@example.com")
		assert.Contains(t, fromAPI, "RCPT TO:<team@example.com>")
		assert.NotContains(t, fromAPI, "default@example.com")
	})

	t.Run("the configuration file wins over a rule of the API", func(t *testing.T) {
		o, _ := setup(t)
		create(t, o, payments)
		create(t, o, model.NotificationRule{Name: "all", Kind: "pullrequest", Channels: []string{"mail"}})

		// A later configuration has a rule with the name of the one of the API.
		o.Rules = []RuleOptions{{Name: "payments", Kind: "pullrequest", Channels: []string{"mail"}}}
		require.NoError(t, o.Init())
		require.ErrorIs(t, o.CheckRule(payments), ErrConfigRule)

		_, err := RunOnce(ctx, o)
		require.ErrorIs(t, err, ErrConfigRule)
		publish(t, "new", "payments")
		r, err := RunOnce(ctx, o)
		require.ErrorIs(t, err, ErrConfigRule)
		assert.Equal(t, Result{Sent: 2}, r, "the one of the configuration and the other one of the API")

		rules, err := o.ListRules(ctx)
		require.NoError(t, err)
		require.Len(t, rules, 3)
		assert.Equal(t, model.NotificationSourceConfig, rules[0].Source)
		assert.Nil(t, rules[0].ID)
		assert.Empty(t, rules[0].Error)
		assert.Equal(t, "all", rules[1].Name)
		assert.Empty(t, rules[1].Error)
		assert.Equal(t, model.NotificationSourceAPI, rules[2].Source)
		assert.Equal(t, ErrConfigRule.Error(), rules[2].Error)
	})

	t.Run("a rule which lost its channel does not stop the others", func(t *testing.T) {
		o, _ := setup(t, RuleOptions{Name: "everything", Kind: "pullrequest", Channels: []string{"mail"}})
		create(t, o, payments)
		o.Channels = o.Channels[:1]
		require.NoError(t, o.Init())

		_, err := RunOnce(ctx, o)
		require.ErrorContains(t, err, `rule "payments" of the API: channel "bare" is not defined`)
		publish(t, "new", "payments")
		r, err := RunOnce(ctx, o)
		require.Error(t, err)
		assert.Equal(t, Result{Sent: 1}, r)
	})

	t.Run("a rule changed or deleted during an evaluation is not followed", func(t *testing.T) {
		o, got := setup(t)
		created := create(t, o, payments)
		run(t, o)
		publish(t, "new", "payments")
		stale, err := o.withStoredRules(ctx)
		require.NoError(t, err)

		fixed := payments
		fixed.Recipients = []string{"fixed@example.com"}
		_, err = database.UpdateNotificationRule(ctx, *created.ID, fixed)
		require.NoError(t, err)
		result := Result{}
		require.NoError(t, stale.rules[0].run(ctx, stale, time.Now, &result))
		assert.Equal(t, Result{}, result)

		// Deleted right after the evaluation started with it.
		stale, err = o.withStoredRules(ctx)
		require.NoError(t, err)
		deleting := stale.rules[0]
		item := []pendingItem{{Item: Item{Key: "x", Data: database.OpenActionData{URL: "https://example.com/x"}}}}
		require.NoError(t, database.DeleteNotificationRule(ctx, *created.ID))
		require.NoError(t, deleting.tell(ctx, "bare", deleting.channel(stale, "bare"), item, time.Now, &result))
		assert.Equal(t, Result{}, result)
		assert.Empty(t, got, "no email was sent")

		require.NoError(t, database.StartNotificationRule(ctx, deleting.key, "h", deleting.channels, []string{"x"}, time.Now(), time.Now()))
		require.NoError(t, database.StartNotificationRule(ctx, "config", "h", []string{"mail"}, []string{"x"}, time.Now(), time.Now()))
		_, err = RunOnce(ctx, o)
		require.ErrorIs(t, err, ErrNoRule)
		names := []string{}
		require.NoError(t, database.DB.QueryRow(ctx,
			"SELECT array(SELECT name FROM notification_rules UNION ALL SELECT rule FROM notification_deliveries)").Scan(&names))
		assert.Equal(t, []string{"config", "config"}, names, "only the deleted rule is forgotten")
	})

	t.Run("a digest due since its rule was created or evaluated is sent", func(t *testing.T) {
		at := func(hour, minute int) time.Time { return time.Date(2026, 12, 28, hour, minute, 0, 0, time.UTC) }
		start := func(t *testing.T, createdAt time.Time) (Options, <-chan string, func(time.Time, ...string)) {
			o, got := setup(t)
			publish(t, "one", "payments")
			r := model.NotificationRule{Name: "daily", Kind: "digest", Channels: []string{"mail"},
				Spec: map[string]any{"schedule": "0 9 * * *"}}
			created := create(t, o, r)
			_, err := database.DB.Exec(ctx, "UPDATE notification_api_rules SET created_at = $1, updated_at = $1", createdAt)
			require.NoError(t, err)
			return o, got, func(when time.Time, recipients ...string) {
				r.Recipients = recipients
				_, err := database.UpdateNotificationRule(ctx, *created.ID, r)
				require.NoError(t, err)
				_, err = database.DB.Exec(ctx, "UPDATE notification_api_rules SET updated_at = $1", when)
				require.NoError(t, err)
			}
		}
		runAt := func(o Options, now time.Time) Result {
			r, err := evaluate(ctx, o, func() time.Time { return now })
			require.NoError(t, err)
			return r
		}

		t.Run("created before, even if edited after", func(t *testing.T) {
			o, got, edit := start(t, at(8, 58))
			edit(at(9, 1), "team@example.com")
			assert.Equal(t, Result{Sent: 1}, runAt(o, at(9, 3)))
			assert.Contains(t, <-got, "RCPT TO:<team@example.com>")
			edit(at(9, 4), "other@example.com")
			assert.Equal(t, 0, runAt(o, at(9, 5)).Sent, "a change does not send it again")
		})

		t.Run("evaluated before and edited after", func(t *testing.T) {
			o, got, edit := start(t, at(7, 0))
			assert.Equal(t, Result{Skipped: 1}, runAt(o, at(8, 59)))
			edit(at(9, 2), "team@example.com")
			assert.Equal(t, Result{Sent: 1}, runAt(o, at(9, 4)))
			assert.Contains(t, <-got, "Udash digest")
		})

		t.Run("moved to another timezone", func(t *testing.T) {
			o, _, _ := start(t, at(9, 30))
			assert.Equal(t, Result{Skipped: 1}, runAt(o, at(9, 31)))
			_, err := database.DB.Exec(ctx, `UPDATE notification_api_rules SET spec = spec || '{"timezone": "America/New_York"}'`)
			require.NoError(t, err)
			assert.Equal(t, 0, runAt(o, at(9, 40)).Sent)
			assert.Equal(t, Result{Sent: 1}, runAt(o, at(14, 1)), "9:00 in New York")
			assert.Equal(t, Result{}, runAt(o, at(14, 6)))
		})

		t.Run("created after", func(t *testing.T) {
			o, _, _ := start(t, at(9, 1))
			assert.Equal(t, Result{Skipped: 1}, runAt(o, at(9, 2)))
		})
	})

	t.Run("a corrected rule tries again from scratch what failed", func(t *testing.T) {
		o, got := setup(t)
		created := create(t, o, payments)
		run(t, o)
		publish(t, "new", "payments")
		key := database.NotificationAPIRuleKey(*created.ID)
		link := []string{"https://example.com/pull/new"}
		require.NoError(t, database.AddNotificationDeliveries(ctx, key, []string{"bare"}, link, time.Now()))
		for range maxAttempts {
			require.NoError(t, database.RecordNotificationFailure(ctx, key, "bare", link, "user unknown", time.Now(), minRetryDelay, maxRetryDelay))
		}
		assert.Equal(t, Result{}, run(t, o), "given up on")

		fixed := payments
		fixed.Recipients = []string{"fixed@example.com"}
		_, err := database.UpdateNotificationRule(ctx, *created.ID, fixed)
		require.NoError(t, err)
		out := strings.Builder{}
		require.NoError(t, Preview(ctx, o, &out))
		assert.Contains(t, out.String(), `would send to "bare"`)
		assert.Equal(t, Result{Sent: 1}, run(t, o))
		assert.Contains(t, <-got, "RCPT TO:<fixed@example.com>")
	})

	t.Run("the configuration does not depend on the rules of the API", func(t *testing.T) {
		o, got := setup(t, RuleOptions{Name: "everything", Kind: "pullrequest", Channels: []string{"mail"}})
		run(t, o)
		publish(t, "new", "payments")

		// As when the command is upgraded before the server migrates the database.
		_, err := database.DB.Exec(ctx, "ALTER TABLE notification_api_rules RENAME TO missing")
		require.NoError(t, err)
		r, err := RunOnce(ctx, o)
		_, renameErr := database.DB.Exec(ctx, "ALTER TABLE missing RENAME TO notification_api_rules")
		require.NoError(t, renameErr)

		require.ErrorContains(t, err, "notification_api_rules")
		assert.Equal(t, Result{Sent: 1}, r)
		assert.Contains(t, <-got, "https://example.com/pull/new")
	})

	t.Run("a preview shows the rules of the API", func(t *testing.T) {
		o, _ := setup(t)
		create(t, o, payments)
		publish(t, "new", "payments")
		out := strings.Builder{}
		require.NoError(t, Preview(ctx, o, &out))
		assert.Contains(t, out.String(), `Rule "payments" is new or changed`)
	})

	t.Run("refuses what cannot be stored or evaluated", func(t *testing.T) {
		o, _ := setup(t)
		for want, change := range map[string]func(*model.NotificationRule){
			"name must be set":     func(r *model.NotificationRule) { r.Name = " " },
			"at most 100":          func(r *model.NotificationRule) { r.Name = strings.Repeat("a", 101) },
			"control characters":   func(r *model.NotificationRule) { r.Name = "a\nb" },
			"null characters":      func(r *model.NotificationRule) { r.Spec = map[string]any{"labels": []any{"a=\x00"}} },
			"unknown kind":         func(r *model.NotificationRule) { r.Kind = "monitor" },
			"no channel set":       func(r *model.NotificationRule) { r.Channels = nil },
			"is not defined":       func(r *model.NotificationRule) { r.Channels = []string{"x"} },
			"needs recipients":     func(r *model.NotificationRule) { r.Recipients = nil },
			"not an email address": func(r *model.NotificationRule) { r.Recipients = []string{"nobody"} },
			"labels has no value":  func(r *model.NotificationRule) { r.Spec = map[string]any{"labels": nil} },
			"label":                func(r *model.NotificationRule) { r.Spec = map[string]any{"label": "x"} },
		} {
			r := payments
			change(&r)
			require.ErrorContains(t, o.CheckRule(r), want)
		}
	})

	t.Run("a channel without recipient can still be tested", func(t *testing.T) {
		o, got := setup(t)
		limited, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		require.ErrorContains(t, SendTest(limited, o, "bare", nil), "--to")
		require.NoError(t, SendTest(limited, o, "bare", []string{"me@example.com"}))
		assert.Contains(t, <-got, "RCPT TO:<me@example.com>")
	})
}
