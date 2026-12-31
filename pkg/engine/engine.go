package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/gc"
	"github.com/updatecli/udash/pkg/notification"
	"github.com/updatecli/udash/pkg/server"
	"github.com/updatecli/udash/pkg/vulnerability"
)

type Options struct {
	Database database.Options
	Server   server.Options
	GC       gc.Options
	// Vulnerability configures the scan of the inventory for known vulnerabilities.
	Vulnerability vulnerability.Options
	// Notification configures who is told about pull requests and pipelines.
	Notification notification.Options
}

type Engine struct {
	Options Options
}

// Start runs the server until it receives SIGINT or SIGTERM.
func (e *Engine) Start() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Restore the default handlers once a signal arrives, so a second one kills the process.
	context.AfterFunc(ctx, stop)

	if err := e.Options.GC.Init(); err != nil {
		return fmt.Errorf("garbage collector options: %w", err)
	}

	if err := e.Options.Vulnerability.Init(); err != nil {
		return fmt.Errorf("vulnerability options: %w", err)
	}
	if err := e.Options.Notification.Init(); err != nil {
		return fmt.Errorf("notification options: %w", err)
	}

	// The inventory searches report the status of each package version against the
	// enabled scanners.
	database.SetVulnerabilityCoverage(e.Options.Vulnerability.Coverage())

	if err := database.Connect(ctx, e.Options.Database); err != nil {
		return fmt.Errorf("connecting to database: %w", err)
	}
	defer database.DB.Close()

	if !e.Options.Database.MigrationDisabled {
		if err := database.RunMigrationUp(ctx); err != nil {
			return fmt.Errorf("running migrations: %w", err)
		}
	}

	go gc.Run(ctx, e.Options.GC)
	go vulnerability.Run(ctx, e.Options.Vulnerability)

	notified := make(chan struct{})
	go func() {
		defer close(notified)
		notification.Run(ctx, e.Options.Notification)
	}()

	s := server.Server{
		Options: e.Options.Server,
	}
	s.Options.Notification = e.Options.Notification

	err := s.Run(ctx)

	// Closing the database before a message just sent is recorded would send it again at
	// the next start. The server can also fail without any signal, hence the stop.
	stop()
	select {
	case <-notified:
	case <-time.After(notification.StopTimeout):
		logrus.Warnf("notifications still running after %s, a message can be sent again", notification.StopTimeout)
	}

	return err
}

// GarbageCollect runs a single garbage collection, outside of the server.
//
// It never migrates the database: the schema belongs to the server, and a dry run
// must not change anything.
func (e *Engine) GarbageCollect(ctx context.Context, dryRun bool) (database.GCResult, error) {
	if err := e.Options.GC.Init(); err != nil {
		return database.GCResult{}, fmt.Errorf("garbage collector options: %w", err)
	}

	// Checked before connecting, so a missing retention is reported as such.
	if !e.Options.GC.Enabled() {
		return database.GCResult{}, gc.ErrDisabled
	}

	if err := database.Connect(ctx, e.Options.Database); err != nil {
		return database.GCResult{}, fmt.Errorf("connecting to database: %w", err)
	}

	return gc.RunOnce(ctx, e.Options.GC, dryRun)
}

// ErrNoScanner is returned when a vulnerability scan is requested without any scanner.
var ErrNoScanner = errors.New("no vulnerability scanner enabled, enable one such as vulnerability.scanners.osv.enabled or name it with --scanner")

// ScanVulnerabilities runs a single vulnerability scan, outside of the server. When
// scanners are named, only those run, whether the configuration enables them or not.
//
// Like GarbageCollect, it never migrates the database.
func (e *Engine) ScanVulnerabilities(ctx context.Context, scanners []string) (vulnerability.Result, error) {
	o := e.Options.Vulnerability
	if err := o.Init(); err != nil {
		return nil, fmt.Errorf("vulnerability options: %w", err)
	}

	if len(scanners) > 0 {
		// Only the set of scanners that run changes. Their settings, such as their purl
		// types, are kept, so that this scan asks about what the server asks about.
		o.DisableAll()
		for _, name := range scanners {
			if !o.Enable(name) {
				return nil, fmt.Errorf("unknown vulnerability scanner %q, expected one of %v", name, vulnerability.ScannerNames)
			}
		}
	}

	enabled := o.EnabledScanners()
	if len(enabled) == 0 {
		return nil, ErrNoScanner
	}

	if err := database.Connect(ctx, e.Options.Database); err != nil {
		return nil, fmt.Errorf("connecting to database: %w", err)
	}

	return vulnerability.RunOnce(ctx, o, enabled)
}

// Notify evaluates the notification rules once, outside of the server.
//
// Like GarbageCollect, it never migrates the database.
func (e *Engine) Notify(ctx context.Context) (notification.Result, error) {
	if err := e.connectForNotifications(ctx); err != nil {
		return notification.Result{}, err
	}

	return notification.RunOnce(ctx, e.Options.Notification)
}

// PreviewNotifications writes to w what Notify would send, without sending anything.
func (e *Engine) PreviewNotifications(ctx context.Context, w io.Writer) error {
	if err := e.connectForNotifications(ctx); err != nil {
		return err
	}

	return notification.Preview(ctx, e.Options.Notification, w)
}

func (e *Engine) connectForNotifications(ctx context.Context) error {
	if err := e.Options.Notification.Init(); err != nil {
		return fmt.Errorf("notification options: %w", err)
	}

	// Checked before connecting, so missing channels are reported as such. The rules can
	// also be in the database.
	if !e.Options.Notification.Enabled() {
		return notification.ErrNoChannel
	}

	if err := database.Connect(ctx, e.Options.Database); err != nil {
		return fmt.Errorf("connecting to database: %w", err)
	}
	return nil
}

// TestNotificationChannel sends a test message to a channel. The recipients, if any, replace its
// own. It needs no database.
func (e *Engine) TestNotificationChannel(ctx context.Context, channel string, recipients []string) error {
	if err := e.Options.Notification.Init(); err != nil {
		return fmt.Errorf("notification options: %w", err)
	}

	return notification.SendTest(ctx, e.Options.Notification, channel, recipients)
}
