package notification

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/text"
)

// Preview writes to w what RunOnce would send, without sending nor recording anything.
func Preview(ctx context.Context, o Options, w io.Writer) error {
	if !o.Enabled() {
		return ErrNoRule
	}

	for _, r := range o.rules {
		if err := r.preview(ctx, o, w); err != nil {
			return fmt.Errorf("rule %q: %w", r.name, err)
		}
	}
	return nil
}

func (r rule) preview(ctx context.Context, o Options, w io.Writer) error {
	now := time.Now()
	matched, err := r.trigger.Items(ctx, now)
	if err != nil {
		return err
	}
	items, _ := splitMuted(matched)

	known, err := database.GetNotificationRuleHash(ctx, r.name, o.rememberedSince(now))
	if err != nil {
		return err
	}

	pending, err := r.pending(ctx, items, now)
	if err != nil {
		return err
	}

	if known != r.hash {
		all, err := r.withBacklog(ctx, matched)
		if err != nil {
			return err
		}
		unmuted, _ := splitMuted(all)
		keys := itemKeys(unmuted)
		resumed, err := r.resumed(ctx, keys, o.rememberedSince(now))
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "Rule %q is new or changed: %s it already matches would not be sent.\n",
			r.name, text.Plural(r.countSkipped(keys, resumed), "item")); err != nil {
			return err
		}
		for name := range pending {
			pending[name] = slices.DeleteFunc(pending[name], func(p pendingItem) bool { return !resumed[target{name, p.Key}] })
		}
		if len(resumed) > 0 {
			return r.printPending(ctx, o, w, pending, now)
		}

		// Printed as an example, since the rule would not send any of it.
		if len(items) == 0 {
			return nil
		}
		examples := make([]pendingItem, 0, len(items))
		for _, item := range items {
			examples = append(examples, pendingItem{Item: item})
		}
		return r.print(ctx, w, "Example message", o.channels[r.channels[0]], examples, now)
	}

	return r.printPending(ctx, o, w, pending, now)
}

func (r rule) printPending(ctx context.Context, o Options, w io.Writer, pending map[string][]pendingItem, now time.Time) error {
	for _, name := range r.channels {
		if len(pending[name]) == 0 {
			if _, err := fmt.Fprintf(w, "Rule %q has nothing to send to %q.\n", r.name, name); err != nil {
				return err
			}
			continue
		}
		if err := r.print(ctx, w, fmt.Sprintf("Rule %q would send to %q", r.name, name), o.channels[name], pending[name], now); err != nil {
			return err
		}
	}
	return nil
}

func (r rule) print(ctx context.Context, w io.Writer, title string, channel Channel, items []pendingItem, now time.Time) error {
	for len(items) > 0 {
		m, n, err := r.nextMessage(ctx, channel, items, now)
		if err != nil {
			return err
		}
		if m == nil {
			_, err = fmt.Fprintf(w, "%s: nothing, the message is empty.\n", title)
		} else {
			_, err = fmt.Fprintf(w, "%s:\n\n%s\n\n%s\n", title, m.Subject, m.Text)
		}
		if err != nil {
			return err
		}
		items = items[n:]
	}
	return nil
}

// SendTest sends a test message to the channel called name.
func SendTest(ctx context.Context, o Options, name string) error {
	channel, found := o.channels[name]
	if !found {
		return fmt.Errorf("notification channel %q is not defined", name)
	}

	return send(ctx, channel, Message{
		Rule:    "test",
		Kind:    "test",
		Subject: "Udash test message",
		Text:    "Udash can send notifications to this channel.\n",
	})
}
