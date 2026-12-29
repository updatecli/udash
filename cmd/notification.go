package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/updatecli/udash/pkg/engine"
	"github.com/updatecli/udash/pkg/notification"
)

var (
	notificationDryRun  bool
	notificationChannel string
	notificationTo      []string

	notificationCmd = &cobra.Command{
		Use:   "notification",
		Short: "manages the notifications sent about pull requests and pipelines",
	}

	notificationRunCmd = &cobra.Command{
		Use:   "run",
		Short: "evaluates the notification rules once",
		Long: `Evaluates the notification rules once, and sends what their channels were not told yet.

The server already does so every notification.interval once a channel is configured. The
rules come from the configuration file and from the API. What a new or changed rule already
matches is never sent. --dry-run prints the messages without sending or recording anything.`,
		Run: func(cmd *cobra.Command, args []string) {
			cobra.CheckErr(runNotification(cmd))
		},
	}

	notificationTestCmd = &cobra.Command{
		Use:   "test",
		Short: "sends a test message to a notification channel",
		Run: func(cmd *cobra.Command, args []string) {
			cobra.CheckErr(runNotificationTest(cmd))
		},
	}
)

func init() {
	notificationRunCmd.Flags().BoolVar(&notificationDryRun, "dry-run", false, "print what would be sent, without sending anything")
	notificationTestCmd.Flags().StringVar(&notificationChannel, "channel", "", "name of the channel to send the test message to")
	notificationTestCmd.Flags().StringSliceVar(&notificationTo, "to", nil, "email addresses to send to, in place of the channel's own")
	cobra.CheckErr(notificationTestCmd.MarkFlagRequired("channel"))

	notificationCmd.AddCommand(notificationRunCmd, notificationTestCmd)
}

// notificationEngine reads the configuration. The channels and rules only come from the
// file, but a missing one is reported by what needs them.
func notificationEngine() (*engine.Engine, error) {
	if err := viper.ReadInConfig(); err != nil {
		if _, notFound := errors.AsType[viper.ConfigFileNotFoundError](err); cfgFile != "" || !notFound {
			return nil, fmt.Errorf("reading configuration file: %w", err)
		}
		logrus.Debugf("no configuration file found, relying on flags and environment variables")
	}

	e := engine.Engine{}
	if err := viper.Unmarshal(&e.Options); err != nil {
		return nil, err
	}
	return &e, nil
}

// interruptible returns a context done on SIGINT or SIGTERM, which leaves a message being
// sent the time to complete and to be recorded. A second signal kills the process.
func interruptible(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func runNotification(cmd *cobra.Command) error {
	ctx, stop := interruptible(cmd.Context())
	defer stop()

	e, err := notificationEngine()
	if err != nil {
		return err
	}

	if notificationDryRun {
		return withoutRule(e.PreviewNotifications(ctx, cmd.OutOrStdout()))
	}

	result, err := e.Notify(ctx)
	if errors.Is(err, notification.ErrNoRule) {
		return withoutRule(err)
	}
	fmt.Printf("Notifications: %s\n", result)
	return err
}

// withoutRule logs a missing rule instead of failing. Rules come and go from the API, so a
// scheduled job must not fail when there are none.
func withoutRule(err error) error {
	if errors.Is(err, notification.ErrNoRule) {
		logrus.Infof("nothing to send: %s", err)
		return nil
	}
	return err
}

func runNotificationTest(cmd *cobra.Command) error {
	e, err := notificationEngine()
	if err != nil {
		return err
	}

	if err := e.TestNotificationChannel(cmd.Context(), notificationChannel, notificationTo); err != nil {
		return err
	}
	fmt.Printf("Test message sent to %q\n", notificationChannel)
	return nil
}
