package server

import (
	"fmt"

	"github.com/updatecli/udash/pkg/notification"
)

// DefaultMaxReportSize is the largest pipeline report accepted when none is
// configured. A report lists every source, condition and target of a pipeline,
// so it can be much larger than any other request the API takes.
const DefaultMaxReportSize int64 = 32 << 20

// Options holds the server options
type Options struct {
	Auth AuthOptions
	// MaxReportSize is the largest pipeline report body accepted, in bytes.
	// Defaults to DefaultMaxReportSize.
	MaxReportSize int64
	// Notification holds the notification settings, already initialized. They come from their
	// own section of the configuration, not from the server section.
	Notification notification.Options `mapstructure:"-"`
}

// Init fills in the defaults and reports what it cannot make sense of.
func (o *Options) Init() error {
	if o.MaxReportSize < 0 {
		return fmt.Errorf("invalid maximum report size %d, it must be positive", o.MaxReportSize)
	}
	if o.MaxReportSize == 0 {
		o.MaxReportSize = DefaultMaxReportSize
	}

	return o.Auth.Init()
}
