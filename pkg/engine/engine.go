package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/gc"
	"github.com/updatecli/udash/pkg/server"
	"github.com/updatecli/udash/pkg/vulnerability"
)

type Options struct {
	Database database.Options
	Server   server.Options
	GC       gc.Options
	// Vulnerability configures the scan of the inventory for known vulnerabilities.
	Vulnerability vulnerability.Options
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

	s := server.Server{
		Options: e.Options.Server,
	}

	return s.Run(ctx)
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
