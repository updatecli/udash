package notification

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/text"
	"github.com/updatecli/udash/pkg/notification/trigger"
)

const (
	// startupDelay leaves the server time to start serving before the first evaluation
	// competes with it for the database.
	startupDelay = time.Minute
	// recordTimeout is how long recording what was sent can take once the server stops.
	recordTimeout = 5 * time.Second
	// stopGrace is how long a message being sent has to complete once the server stops.
	// Interrupting it right away would not tell whether it was accepted.
	stopGrace = 10 * time.Second
	// StopTimeout is how long Run can take to return once its context is done.
	StopTimeout = stopGrace + recordTimeout + time.Second
	// ruleMemory is how long a rule which is not evaluated anymore is remembered. After
	// that it starts anew, rather than sending all it missed. It leaves some margin to a job
	// running the rules once a week.
	ruleMemory = 14 * 24 * time.Hour
	// maxAttempts is how many times a message is sent before giving up.
	maxAttempts = 10
	// minRetryDelay is the time before the second attempt. It doubles after every failure,
	// up to maxRetryDelay.
	minRetryDelay = 5 * time.Minute
	maxRetryDelay = 6 * time.Hour
)

// Result counts what an evaluation of the rules did.
type Result struct {
	// Sent and Failed count the messages.
	Sent   int
	Failed int
	// Skipped counts what new or changed rules already matched, which is not sent.
	Skipped int
}

func (r Result) String() string {
	return fmt.Sprintf("%s sent, %d failed, %d existing items skipped", text.Plural(r.Sent, "message"), r.Failed, r.Skipped)
}

// Run evaluates the rules every interval, until ctx is done.
//
// It is meant to run in its own goroutine next to the server. A failed evaluation is
// logged and never stops it, the next one simply tries again.
func Run(ctx context.Context, o Options) {
	if !o.Enabled() {
		logrus.Debugf("notifications disabled, set notification.channels to enable them")
		return
	}

	logrus.Infof("notifications enabled with %s configured, evaluated every %s along with the ones of the API", text.Plural(len(o.rules), "rule"), o.Interval)

	// The timer is only reset once an evaluation is over, so that a slow one does not queue
	// another right behind it, as a ticker would.
	timer := time.NewTimer(startupDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			result, err := RunOnce(ctx, o)
			switch {
			case errors.Is(err, database.ErrNotificationLocked), errors.Is(err, ErrNoRule):
				logrus.Debugf("notifications skipped: %s", err)
			case err != nil && ctx.Err() == nil:
				logrus.Errorf("notifications failed: %s", err)
			}
			if result != (Result{}) {
				logrus.Infof("notifications: %s", result)
			}

			timer.Reset(o.Interval)
		}
	}
}

// RunOnce evaluates every rule once, and sends what their channels were not told yet. Only
// one evaluation runs at a time across every udash instance sharing the database: the
// others return database.ErrNotificationLocked.
//
// A failing rule or channel does not prevent the others from running. The error returned
// joins their failures.
func RunOnce(ctx context.Context, o Options) (Result, error) {
	return evaluate(ctx, o, time.Now)
}

func evaluate(ctx context.Context, o Options, clock func() time.Time) (Result, error) {
	result := Result{}
	if !o.Enabled() {
		return result, ErrNoChannel
	}

	unlock, err := database.LockNotifications(ctx)
	if err != nil {
		return result, err
	}
	defer unlock()

	// The rules of the configuration file run even when the API rules cannot be read.
	errs := []error{}
	if err := database.CleanNotificationRules(ctx); err != nil {
		errs = append(errs, err)
	}

	o, err = o.withStoredRules(ctx)
	if err != nil {
		errs = append(errs, err)
	} else if len(o.rules) == 0 && len(errs) == 0 {
		return result, ErrNoRule
	}
	for _, r := range o.rules {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if err := r.run(ctx, o, clock, &result); err != nil {
			errs = append(errs, fmt.Errorf("rule %q: %w", r.name, err))
		}
	}
	return result, errors.Join(errs...)
}

// rememberedSince returns when a rule must have been evaluated last not to start anew.
func (o Options) rememberedSince(now time.Time) time.Time {
	return now.Add(-max(ruleMemory, 2*o.Interval))
}

// channel returns the channel called name, set to the recipients of the rule if it has some.
func (r rule) channel(o Options, name string) Channel {
	if c, found := r.addressed[name]; found {
		return c
	}
	return o.channels[name]
}

// current tells whether the rule is still up to date. An API rule can be changed or deleted while
// other rules are evaluated. The next evaluation then uses the new version.
func (r rule) current(ctx context.Context) (bool, error) {
	if r.id == nil {
		return true, nil
	}
	current, err := database.IsNotificationRuleCurrent(ctx, *r.id, r.savedAt)
	if err == nil && !current {
		logrus.Infof("notification rule %q was changed or deleted, leaving it to the next evaluation", r.name)
	}
	return current, err
}

// run evaluates a single rule.
func (r rule) run(ctx context.Context, o Options, clock func() time.Time, result *Result) error {
	if current, err := r.current(ctx); err != nil || !current {
		return err
	}

	now := clock()
	matched, err := r.trigger.Items(ctx, now)
	if err != nil {
		return err
	}
	items, _ := splitMuted(matched)

	known, evaluatedAt, err := database.GetNotificationRuleState(ctx, r.key, o.rememberedSince(now))
	if err != nil {
		return err
	}
	recorded := matched
	if known != r.hash {
		if recorded, err = r.withBacklog(ctx, matched); err != nil {
			return err
		}
	}
	toRecord, muted := splitMuted(recorded)
	keys := itemKeys(toRecord)

	if err := database.MuteNotificationDeliveries(ctx, r.key, r.channels, itemKeys(muted), now); err != nil {
		return err
	}

	if known != r.hash {
		// What the rule matches already is not news. Sending it would flood the channels
		// every time a rule is added or changed.
		resumed, err := r.resumed(ctx, toRecord, evaluatedAt, o.rememberedSince(now))
		if err != nil {
			return err
		}
		due := r.dueKeys(toRecord, evaluatedAt, o.rememberedSince(now))
		if err := database.AddNotificationDeliveries(ctx, r.key, r.channels, due, now); err != nil {
			return err
		}
		if err := database.StartNotificationRule(ctx, r.key, r.hash, r.channels, keys, now, o.rememberedSince(now)); err != nil {
			return err
		}
		skipped := r.countSkipped(keys, resumed)
		logrus.Infof("notification rule %q is new or changed, skipping %s it already matches",
			r.name, text.Plural(skipped, "item"))
		result.Skipped += skipped
	} else {
		if err := database.AddNotificationDeliveries(ctx, r.key, r.channels, keys, now); err != nil {
			return err
		}
		if err := database.KeepNotificationRule(ctx, r.key, now); err != nil {
			return err
		}
	}

	pending, err := r.pending(ctx, items, now, nil)
	if err != nil {
		return err
	}

	errs := []error{}
	for _, name := range r.channels {
		if len(pending[name]) == 0 {
			continue
		}
		if err := r.tell(ctx, name, r.channel(o, name), pending[name], clock, result); err != nil {
			errs = append(errs, fmt.Errorf("channel %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// withBacklog adds to matched what a rule which starts must not tell about later, although
// it is too old to be matched now.
func (r rule) withBacklog(ctx context.Context, matched []Item) ([]Item, error) {
	t, ok := r.trigger.(trigger.Backlogger)
	if !ok {
		return matched, nil
	}
	backlog, err := t.Backlog(ctx)
	if err != nil {
		return nil, err
	}

	all := slices.Clone(matched)
	seen := map[string]bool{}
	for _, key := range itemKeys(matched) {
		seen[key] = true
	}
	for _, item := range backlog {
		if !seen[item.Key] {
			all = append(all, item)
		}
	}
	return all, nil
}

// target is a channel to tell about a key.
type target struct{ channel, key string }

// dueKeys returns the keys of what became due while the rule existed, but after it was last
// evaluated, such as a digest scheduled right before the rule changed. evaluatedAt is zero for a
// rule never evaluated, or so long ago that it starts anew, see ruleMemory.
func (r rule) dueKeys(items []Item, evaluatedAt, rememberedSince time.Time) []string {
	since := evaluatedAt
	if since.IsZero() && r.createdAt.After(rememberedSince) {
		since = r.createdAt
	}
	keys := []string{}
	if since.IsZero() {
		return keys
	}
	for _, item := range items {
		if item.Due.After(since) {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

// resumed returns what is still sent when the rule starts with another definition: what became
// due since it was last evaluated, and what failed since the given time, see
// StartNotificationRule.
func (r rule) resumed(ctx context.Context, items []Item, evaluatedAt, since time.Time) (map[target]bool, error) {
	deliveries, err := database.ListNotificationDeliveries(ctx, r.key, itemKeys(items))
	if err != nil {
		return nil, err
	}

	resumed := map[target]bool{}
	for _, key := range r.dueKeys(items, evaluatedAt, since) {
		for _, channel := range r.channels {
			resumed[target{channel, key}] = true
		}
	}
	for _, d := range deliveries {
		switch {
		case d.Sent:
			delete(resumed, target{d.Channel, d.Key})
		case !d.UpdatedAt.Before(since.UTC()) && slices.Contains(r.channels, d.Channel):
			resumed[target{d.Channel, d.Key}] = true
		}
	}
	return resumed, nil
}

// countSkipped counts the keys no channel is told about when the rule starts.
func (r rule) countSkipped(keys []string, resumed map[target]bool) int {
	skipped := 0
	for _, key := range keys {
		if !slices.ContainsFunc(r.channels, func(channel string) bool { return resumed[target{channel, key}] }) {
			skipped++
		}
	}
	return skipped
}

// pendingItem is an item a channel must be told about.
type pendingItem struct {
	Item
	// attempts counts the messages about it which failed.
	attempts int
}

// pending returns the items each channel must be told about at now. An item without any
// delivery recorded is one of them. The failures of the resumed ones do not count, which is
// how a preview tells what starting the rule would reset.
func (r rule) pending(ctx context.Context, items []Item, now time.Time, resumed map[target]bool) (map[string][]pendingItem, error) {
	deliveries, err := database.ListNotificationDeliveries(ctx, r.key, itemKeys(items))
	if err != nil {
		return nil, err
	}

	waiting, attempts := map[target]bool{}, map[target]int{}
	for _, d := range deliveries {
		if resumed[target{d.Channel, d.Key}] {
			continue
		}
		attempts[target{d.Channel, d.Key}] = d.Attempts
		waiting[target{d.Channel, d.Key}] = d.Sent || d.Attempts >= maxAttempts || d.NextAttemptAt.After(now.UTC())
	}

	pending := map[string][]pendingItem{}
	for _, channel := range r.channels {
		for _, item := range items {
			if t := (target{channel, item.Key}); !waiting[t] {
				pending[channel] = append(pending[channel], pendingItem{Item: item, attempts: attempts[t]})
			}
		}
		// The ones a channel refuses go last: tell stops at the first message which fails.
		slices.SortStableFunc(pending[channel], func(a, b pendingItem) int { return cmp.Compare(a.attempts, b.attempts) })
	}
	return pending, nil
}

// message describes items, or returns nil when they need no message.
func (r rule) message(ctx context.Context, items []Item, now time.Time) (*Message, error) {
	m, err := r.trigger.Message(ctx, items, now)
	if err != nil || m == nil {
		return nil, err
	}
	m.Rule, m.Kind = r.name, r.kind
	return m, nil
}

// batchSize returns how many of the first items can share a message. Every failure halves
// it, so that one item a channel refuses ends up alone rather than holding back the others.
// The items which failed more often than the first are left for another message.
func batchSize(items []pendingItem) int {
	n := 0
	for n < len(items) && items[n].attempts == items[0].attempts && n < max(1, trigger.MaxListed>>items[0].attempts) {
		n++
	}
	return n
}

// nextMessage describes the first of pending, as many as a single message to c can
// name, and returns how many they are. The message is nil when they need none.
func (r rule) nextMessage(ctx context.Context, c Channel, pending []pendingItem, now time.Time) (*Message, int, error) {
	n := batchSize(pending)
	items := make([]Item, 0, n)
	for _, p := range pending[:n] {
		items = append(items, p.Item)
	}
	for {
		m, err := r.message(ctx, items[:n], now)
		if err != nil || m == nil || n == 1 {
			return m, n, err
		}
		if limited, ok := c.(channel.Limited); !ok || limited.Fits(*m) {
			return m, n, nil
		}
		n = (n + 1) / 2
	}
}

// tell sends a channel as many messages as it takes to name every item, and stops at the
// first which fails: the items left are tried at the next evaluation.
func (r rule) tell(ctx context.Context, name string, channel Channel, items []pendingItem, clock func() time.Time, result *Result) error {
	for len(items) > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		m, n, err := r.nextMessage(ctx, channel, items, clock())
		if err != nil {
			return err
		}
		keys := make([]string, 0, n)
		for _, item := range items[:n] {
			keys = append(keys, item.Key)
		}
		if current, err := r.current(ctx); err != nil || !current {
			return err
		}
		if err := r.tellOne(ctx, name, channel, m, keys, clock, result); err != nil {
			return err
		}
		items = items[n:]
	}
	return nil
}

// tellOne sends a channel a single message about keys, and records how it went. A nil
// message is not sent.
func (r rule) tellOne(ctx context.Context, name string, channel Channel, m *Message, keys []string, clock func() time.Time, result *Result) error {
	var err error
	if m != nil {
		err = send(ctx, channel, *m)
		// A message interrupted by the server stopping does not count as an attempt.
		if err != nil && ctx.Err() != nil {
			return err
		}
	}

	// What was sent must be recorded even when the server is stopping, otherwise it is
	// sent again once it is back.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	if err != nil {
		result.Failed++
		return errors.Join(err, database.RecordNotificationFailure(recordCtx, r.key, name, keys,
			err.Error(), clock(), minRetryDelay, maxRetryDelay))
	}

	if m != nil {
		result.Sent++
	}
	return database.RecordNotificationSent(recordCtx, r.key, name, keys, clock())
}

// send sends m. Once ctx is done, it still leaves the channel stopGrace to answer.
func send(ctx context.Context, c Channel, m Message) error {
	timeout := channel.SendTimeout
	if slow, ok := c.(channel.Slow); ok {
		timeout = slow.Timeout()
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(stopGrace, cancel) })()

	return channel.CleanError(c.Send(sendCtx, m))
}

// splitMuted separates the items worth a message from the muted ones.
func splitMuted(matched []Item) (items, muted []Item) {
	for _, item := range matched {
		if item.Muted {
			muted = append(muted, item)
		} else {
			items = append(items, item)
		}
	}
	return items, muted
}

func itemKeys(items []Item) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.Key)
	}
	return keys
}
