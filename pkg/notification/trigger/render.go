package trigger

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/text"
)

var (
	webCredentials = regexp.MustCompile(`(?i)\b(https?://)[^/?#\s]*@`)
	// The user of another protocol, as in "ssh://git@example.com", is part of the address.
	otherPassword = regexp.MustCompile(`(://[^/?#\s:@]*):[^/?#\s]*@`)
)

// WithoutCredentials returns a without the credentials its urls can hold, such as the token
// a repository is cloned with.
func WithoutCredentials(a database.OpenActionData) database.OpenActionData {
	for _, field := range []*string{&a.URL, &a.Title, &a.Repository} {
		*field = webCredentials.ReplaceAllString(*field, "$1")
		*field = otherPassword.ReplaceAllString(*field, "$1@")
	}
	return a
}

// ReportURL links to a report in the frontend, or is empty when its url is not known.
func (c Context) ReportURL(id string) string {
	if c.BaseURL == "" || id == "" {
		return ""
	}
	return c.BaseURL + "/pipeline/reports/" + id
}

// PullRequestTitle returns the title of a pull request, or its url without one, as a line.
func PullRequestTitle(a database.OpenActionData) string {
	title := text.SingleLine(a.Title)
	if title == "" {
		title = text.SingleLine(a.URL)
	}
	return strings.TrimSpace(text.Truncate(title, maxTitleLength))
}

// WritePullRequests lists the first pull requests out of total.
func (c Context) WritePullRequests(b *strings.Builder, actions []database.OpenActionData, total int) {
	for i, a := range actions {
		if i == MaxListed {
			break
		}
		fmt.Fprintf(b, "- %s\n  %s\n", PullRequestTitle(a), text.SingleLine(a.URL))
		if a.Repository != "" {
			fmt.Fprintf(b, "  Repository: %s", text.SingleLine(a.Repository))
			if a.Branch != "" {
				fmt.Fprintf(b, " (%s)", text.SingleLine(a.Branch))
			}
			b.WriteString("\n")
		}
		if len(a.Pipelines) > 0 {
			if link := c.ReportURL(a.Pipelines[0].ID); link != "" {
				fmt.Fprintf(b, "  Report: %s\n", link)
			}
		}
	}
	WriteMore(b, min(len(actions), MaxListed), total)
}

// WriteMore tells how many entries out of total are left out.
func WriteMore(b *strings.Builder, listed, total int) {
	if total > listed {
		fmt.Fprintf(b, "- and %d more\n", total-listed)
	}
}
