// Package httpclient builds the HTTP clients udash uses to call other services.
//
// Every client it builds has a timeout and introduces itself with the udash
// User-Agent. What is particular to a service, such as how large an answer may
// be, which status is worth a retry or how answers are cached, stays with the
// code calling that service.
package httpclient

import (
	"net/http"
	"time"

	"github.com/updatecli/udash/pkg/version"
)

// UserAgent is what udash introduces itself as: "udash/<version>", or "udash"
// alone for a build which carries no version, such as a development one.
func UserAgent() string {
	if version.Version == "" {
		return "udash"
	}
	return "udash/" + version.Version
}

// New returns a client giving up on a request, answer included, after timeout.
//
// A timeout is required: a client without one waits forever on a service which
// accepts the connection and never answers. New panics on a timeout lower than
// one nanosecond, which is a programming mistake rather than a runtime condition.
//
// The proxy settings of the environment, HTTPS_PROXY and NO_PROXY among them,
// are honored as they are by Go's default client.
func New(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		panic("httpclient: a client needs a positive timeout")
	}

	return &http.Client{
		Timeout: timeout,
		Transport: &userAgentTransport{
			next:      http.DefaultTransport.(*http.Transport).Clone(),
			userAgent: UserAgent(),
		},
	}
}

// userAgentTransport sets the User-Agent of every request which does not set
// one already.
type userAgentTransport struct {
	next      http.RoundTripper
	userAgent string
}

func (t *userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("User-Agent") != "" {
		return t.next.RoundTrip(req)
	}

	// A RoundTripper must not modify the request it is given.
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", t.userAgent)

	return t.next.RoundTrip(req)
}
