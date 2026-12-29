package notification

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/trigger"
	"github.com/updatecli/udash/pkg/notification/trigger/digest"
	"github.com/updatecli/udash/pkg/notification/trigger/pullrequest"
)

// readOptions reads options the way the commands do.
func readOptions(t *testing.T, config string) Options {
	t.Helper()
	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(config)))
	o := struct{ Notification Options }{}
	require.NoError(t, v.Unmarshal(&o))
	return o.Notification
}

func TestOptionsInit(t *testing.T) {
	t.Run("disabled with defaults when nothing is set", func(t *testing.T) {
		o := Options{}
		require.NoError(t, o.Init())
		assert.False(t, o.Enabled())
		assert.Equal(t, DefaultInterval, o.Interval)
	})

	t.Run("environment variables are fallbacks", func(t *testing.T) {
		t.Setenv("UDASH_NOTIFICATION_INTERVAL", "1h")
		t.Setenv("UDASH_NOTIFICATION_BASE_URL", "https://udash.example.com/")

		o := Options{}
		require.NoError(t, o.Init())
		assert.Equal(t, time.Hour, o.Interval)
		assert.Equal(t, "https://udash.example.com", o.BaseURL)

		o = Options{Interval: 2 * time.Hour, BaseURL: "https://other.example.com"}
		require.NoError(t, o.Init())
		assert.Equal(t, 2*time.Hour, o.Interval)
		assert.Equal(t, "https://other.example.com", o.BaseURL)
	})

	t.Run("reads every kind from a configuration file", func(t *testing.T) {
		t.Setenv("TEST_SMTP_PASSWORD", "pa$$word")
		t.Setenv("TEST_SLACK_TOKEN", "xoxb-test")
		token := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(token, []byte("secret\n"), 0o600))

		o := readOptions(t, `
notification:
  interval: 10m
  channels:
    - name: Mail
      kind: email
      spec:
        host: smtp.example.com:587
        from: Udash <udash@example.com>
        to: [platform@example.com]
        username: udash
        passwordEnv: TEST_SMTP_PASSWORD
    - name: room
      kind: matrix
      spec:
        homeserver: https://matrix.example.com
        userID: "@udash:example.com"
        roomID: "!abc:example.com"
        accessTokenFile: `+token+`
    - name: slack
      kind: slack
      spec: {channelID: C0123456789, tokenEnv: TEST_SLACK_TOKEN}
    - name: hook
      kind: webhook
      spec: {url: "https://example.com/hook"}
  rules:
    - name: critical
      kind: pullrequest
      channels: [slack, room, slack]
      spec:
        labels: ["Priority=Critical", "Team"]
        results: ["✔"]
    - name: weekly
      kind: digest
      channels: [Mail, hook]
      spec: {schedule: "0 9 * * 1", timezone: Europe/Brussels, sendEmpty: true}
`)
		require.NoError(t, o.Init())
		assert.Equal(t, 10*time.Minute, o.Interval)
		assert.Len(t, o.channels, 4)
		require.Len(t, o.rules, 2)

		assert.Equal(t, []string{"room", "slack"}, o.rules[0].channels)
		assert.IsType(t, &pullrequest.Trigger{}, o.rules[0].trigger)
		assert.Equal(t, []any{"Priority=Critical", "Team"}, o.Rules[0].Spec["labels"], "labels are case sensitive")

		assert.IsType(t, &digest.Trigger{}, o.rules[1].trigger)
		assert.Equal(t, true, o.Rules[1].Spec["sendempty"])
	})

	webhook := ChannelOptions{Name: "hook", Kind: "webhook", Spec: map[string]any{"url": "https://example.com"}}
	digest := func(spec map[string]any) Options {
		return Options{Channels: []ChannelOptions{webhook},
			Rules: []RuleOptions{{Name: "r", Kind: "digest", Channels: []string{"hook"}, Spec: spec}}}
	}
	channel := func(kind string, spec map[string]any) Options {
		return Options{Channels: []ChannelOptions{{Name: "c", Kind: kind, Spec: spec}}}
	}
	pullRequest := func(spec map[string]any) Options {
		return Options{Channels: []ChannelOptions{webhook},
			Rules: []RuleOptions{{Name: "r", Kind: "pullrequest", Channels: []string{"hook"}, Spec: spec}}}
	}
	mail := func(key string, value any) Options {
		spec := map[string]any{"host": "smtp.example.com:587", "from": "a@example.com", "to": []any{"b@example.com"}}
		spec[key] = value
		return channel("email", spec)
	}

	mailWithoutTo := ChannelOptions{Name: "mail", Kind: "email", Spec: map[string]any{"host": "smtp.example.com:587", "from": "a@example.com"}}
	withRecipients := func(c ChannelOptions, recipients ...string) Options {
		return Options{Channels: []ChannelOptions{c},
			Rules: []RuleOptions{{Name: "r", Kind: "pullrequest", Channels: []string{c.Name}, Recipients: recipients}}}
	}
	manyRecipients := []string{}
	for i := range maxRecipients + 1 {
		manyRecipients = append(manyRecipients, fmt.Sprintf("a%d@example.com", i))
	}

	for _, tt := range []struct {
		name string
		o    Options
		want string
	}{
		{"an interval too short", Options{Interval: time.Second}, "at least 1m0s"},
		{"a base url without scheme", Options{BaseURL: "udash.example.com"}, "http or https"},
		{"a channel without name", Options{Channels: []ChannelOptions{{Kind: "webhook"}}}, "no name"},
		{"a channel without kind", channel("", nil), "no kind set, expected one of discord, email, matrix, mattermost, slack, teams, webhook"},
		{"an unknown channel kind", channel("pigeon", nil), `unknown kind "pigeon", expected one of discord, email, matrix, mattermost, slack, teams, webhook`},
		{"a channel defined twice", Options{Channels: []ChannelOptions{webhook, webhook}}, "defined twice"},
		{"an unknown rule kind", Options{Rules: []RuleOptions{{Name: "r", Kind: "monitor"}}}, "expected one of digest, pullrequest"},
		{"a rule without channel", Options{Rules: []RuleOptions{{Name: "r", Kind: "digest"}}}, "no channel set"},
		{"a rule with an unknown channel", Options{Rules: []RuleOptions{{Name: "r", Kind: "digest", Channels: []string{"x"}}}}, `"x" is not defined`},
		{"a misspelled setting", channel("webhook", map[string]any{"url": "https://example.com", "urll": "x"}), "urll"},
		{"a webhook without url", channel("webhook", nil), "one of url, urlEnv or urlFile is required"},
		{"a webhook with a bad url", channel("webhook", map[string]any{"url": "example.com"}), "http or https"},
		{"a secret set twice", channel("webhook", map[string]any{"url": "https://example.com", "urlEnv": "X"}), "only one of url, urlEnv and urlFile"},
		{"an unset variable", channel("webhook", map[string]any{"urlEnv": "TEST_UDASH_UNSET"}), `"TEST_UDASH_UNSET" is unset or empty`},
		{"a missing file", channel("webhook", map[string]any{"urlFile": "/does/not/exist"}), "/does/not/exist"},
		{"slack without channel", channel("slack", map[string]any{"token": "x"}), "channelID is required"},
		{"discord without channel", channel("discord", map[string]any{"token": "x"}), "channelID is required"},
		{"discord without token", channel("discord", map[string]any{"channelID": "1"}), "one of token, tokenEnv or tokenFile"},
		{"mattermost without server", channel("mattermost", map[string]any{"channelID": "1", "token": "x"}), "server must be"},
		{"another url than a teams one", channel("teams", map[string]any{"url": "https://example.com/hook"}), "not a Microsoft Teams"},
		{"a matrix room alias", channel("matrix", map[string]any{"homeserver": "https://example.com", "userID": "@a:b", "roomID": "#a:b"}), "internal id"},
		{"an smtp host without port", mail("host", "smtp.example.com"), "smtp.example.com:587"},
		{"implicit TLS", mail("host", "smtp.example.com:465"), "STARTTLS"},
		{"a bad recipient", mail("to", []any{"nobody"}), "not an email address"},
		{"a username alone", mail("username", "udash"), "must be set together"},
		{"a digest without schedule", digest(nil), "schedule is required"},
		{"a bad schedule", digest(map[string]any{"schedule": "monday"}), "monday"},
		{"an interval as schedule", digest(map[string]any{"schedule": "@every 1h"}), "@every"},
		{"a schedule which never happens", digest(map[string]any{"schedule": "0 0 30 2 *"}), "never happens"},
		{"an unknown timezone", digest(map[string]any{"schedule": "@daily", "timezone": "Mars/Base"}), "timezone"},
		{"a rule named like one of the API", Options{Channels: []ChannelOptions{webhook}, Rules: []RuleOptions{{Name: "api:x", Kind: "pullrequest", Channels: []string{"hook"}}}}, "cannot start with"},
		{"recipients without email channel", withRecipients(webhook, "a@example.com"), "only for email channels"},
		{"an email channel left without recipient", withRecipients(mailWithoutTo), "needs recipients"},
		{"a bad recipient of a rule", withRecipients(mailWithoutTo, "nobody"), "not an email address"},
		{"too many recipients", withRecipients(mailWithoutTo, manyRecipients...), "at most 50 recipients"},
		{"a filter without value", pullRequest(map[string]any{"labels": nil}), "labels has no value"},
		{"an empty label", pullRequest(map[string]any{"labels": []any{"=x"}}), "key=value"},
		{"a label listed twice", pullRequest(map[string]any{"labels": []any{"a=1", "a=2"}}), "listed twice"},
		{"an unknown result", pullRequest(map[string]any{"results": []any{"failed"}}), "unknown result"},
	} {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			assert.ErrorContains(t, tt.o.Init(), tt.want)
		})
	}

	t.Run("a setting out of its spec is refused", func(t *testing.T) {
		const channels = `
notification:
  channels:
    - {name: hook, kind: webhook, spec: {url: "https://example.com"}}
`
		o := readOptions(t, channels+`
  rules:
    - {name: r, kind: pullrequest, channels: [hook], labels: ["priority=critical"]}
`)
		require.ErrorContains(t, o.Init(), `rule "r": unknown settings labels`)

		o = readOptions(t, strings.Replace(channels, "spec: {", "url: x, spec: {", 1))
		require.ErrorContains(t, o.Init(), `channel "hook": unknown settings url`)
	})

	t.Run("an unquoted secret is refused without being shown", func(t *testing.T) {
		o := mail("password", 123456)
		err := o.Init()
		require.ErrorContains(t, err, "quote the value")
		assert.NotContains(t, err.Error(), "123456")
	})

	t.Run("the hash only follows the definition of the rule", func(t *testing.T) {
		hash := func(o Options) string {
			require.NoError(t, o.Init())
			return o.rules[0].hash
		}
		daily := hash(digest(map[string]any{"schedule": "@daily", "sendEmpty": true}))
		assert.Equal(t, daily, hash(digest(map[string]any{"sendEmpty": true, "schedule": "@daily"})))
		assert.NotEqual(t, daily, hash(digest(map[string]any{"schedule": "@weekly", "sendEmpty": true})))

		// The frontend and the API do not write a rule the same way.
		assert.Equal(t, hash(digest(map[string]any{"schedule": "0 9 * * 1", "labels": []any{}, "sendEmpty": false})),
			hash(digest(map[string]any{"Schedule": " 0 9  * * 1", "timezone": "UTC"})))
		assert.NotEqual(t, hash(digest(map[string]any{"schedule": "@daily"})),
			hash(digest(map[string]any{"schedule": "@daily", "timezone": "Europe/Brussels"})))
		assert.Equal(t, hash(pullRequest(nil)), hash(pullRequest(map[string]any{"labels": []any{}, "repositories": []any{}, "results": []any{}})))
		for _, filter := range []map[string]any{
			{"labels": []any{"a=1"}}, {"repositories": []any{"https://example.com/a"}}, {"results": []any{"✔"}},
		} {
			assert.NotEqual(t, hash(pullRequest(nil)), hash(pullRequest(filter)))
		}
	})
}

func TestRepositoriesAreChecked(t *testing.T) {
	for _, repositories := range [][]any{{""}, make([]any, database.MaxRepositories/2+1)} {
		for i := range repositories {
			if len(repositories) > 1 {
				repositories[i] = fmt.Sprintf("https://example.com/%d", i)
			}
		}
		_, err := pullrequest.New(map[string]any{"repositories": repositories}, trigger.Context{})
		require.ErrorContains(t, err, "repositor")
		_, err = digest.New(map[string]any{"schedule": "0 9 * * *", "repositories": repositories}, trigger.Context{})
		require.ErrorContains(t, err, "repositor")
	}
}
