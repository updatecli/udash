// Package channeltest holds what the tests of the channels share.
package channeltest

import (
	"io"
	"net/http"
	"strings"

	"github.com/updatecli/udash/pkg/notification/channel"
)

// Message is a message holding what some services interpret.
var Message = channel.Message{Rule: "r", Kind: "digest", Subject: "Subject", Text: "Some <!channel> & text\n", Data: map[string]int{"n": 1}}

// RoundTripper answers requests without any network.
type RoundTripper func(*http.Request) (*http.Response, error)

// RoundTrip implements http.RoundTripper.
func (f RoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Answer is the JSON answer of a server.
func Answer(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
