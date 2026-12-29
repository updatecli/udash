// Package text writes what the messages hold: it shortens it, and keeps what comes from the
// reports from being interpreted by the services.
package text

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// groupMentions matches what notifies many people at once on Discord, Matrix or Mattermost,
// and "<@", which starts every mention of a user or a role on Discord. What follows does not
// matter: some services ignore a trailing "_", for instance.
var groupMentions = regexp.MustCompile(`(?i)<@|@(all|channel|everyone|here|room)`)

// urlPattern matches a url. It stops at the characters which could start a link with another
// target.
const urlPattern = "https?://[^\\s\\[\\]<>`\\\\]+"

var (
	urlOrGroupMention = regexp.MustCompile(urlPattern + "|" + groupMentions.String())
	// urlOrMention also matches the "@" of what can be the name of anyone, which an email
	// address is not.
	urlOrMention = regexp.MustCompile(urlPattern + `|\B@\b|` + groupMentions.String())
)

// BreakMentions keeps a title coming from a report from notifying a whole channel, with an
// invisible space after the "@". The urls can still be followed.
func BreakMentions(s string) string {
	return breakMentions(s, urlOrGroupMention)
}

// BreakAllMentions is BreakMentions for a service where a bot also notifies the people and
// the groups named in its messages, as the scope of a npm package can.
func BreakAllMentions(s string) string {
	return breakMentions(s, urlOrMention)
}

func breakMentions(s string, pattern *regexp.Regexp) string {
	return pattern.ReplaceAllStringFunc(s, func(match string) string {
		scheme, rest, isURL := strings.Cut(match, "://")
		if !isURL {
			return strings.Replace(match, "@", "@\u200b", 1)
		}

		// An "@" can be encoded anywhere but before the host, where it ends a user name. The
		// name is left out then: it is not part of the address.
		host, path := rest, ""
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			host, path = rest[:i], rest[i:]
		}
		if groupMentions.MatchString(host) {
			host = host[strings.LastIndex(host, "@")+1:]
		}
		return scheme + "://" + host + groupMentions.ReplaceAllStringFunc(path, func(mention string) string {
			return strings.Replace(mention, "@", "%40", 1)
		})
	})
}

// markdownSyntax matches what Markdown interprets within a line, and urls.
var markdownSyntax = regexp.MustCompile(urlPattern + "|[\\\\*_~`|#\\[\\](]")

// urlEncoder encodes what Markdown interprets in a url, which a backslash would break.
var urlEncoder = strings.NewReplacer("~", "%7E", "*", "%2A", "|", "%7C", "(", "%28", ")", "%29")

// EscapeMarkdown keeps a title coming from a report from being read as Markdown, such as a
// link hiding its target. The urls can still be followed.
func EscapeMarkdown(s string) string {
	return markdownSyntax.ReplaceAllStringFunc(s, func(match string) string {
		if len(match) == 1 {
			return `\` + match
		}

		// What surrounds a url, as in "(https://example.com)", is not part of it.
		end := len(match)
		for ; end > 0; end-- {
			last := match[end-1]
			unbalanced := last == ')' && strings.Count(match[:end], ")") > strings.Count(match[:end], "(")
			if !unbalanced && !strings.ContainsRune("*~|", rune(last)) {
				break
			}
		}
		around := strings.NewReplacer("*", `\*`, "~", `\~`, "|", `\|`).Replace(match[end:])
		return urlEncoder.Replace(match[:end]) + around
	})
}

// Length counts characters as the services with the strictest count do: an emoji can
// count for two.
func Length(s string) int {
	return len(utf16.Encode([]rune(s)))
}

const truncated = "…\n"

// Truncate shortens s to limit characters, as Length counts them.
func Truncate(s string, limit int) string {
	return truncateBy(s, limit, utf16.RuneLen)
}

// TruncateJSON shortens s to limit bytes once written as JSON.
func TruncateJSON(s string, limit int) string {
	return truncateBy(s, limit, func(r rune) int {
		switch {
		case r == '"' || r == '\\':
			return 2
		case r < ' ' || strings.ContainsRune("<>&\u2028\u2029", r):
			return 6
		}
		return utf8.RuneLen(r)
	})
}

// truncateBy shortens s until the sizes of its characters add up to limit at most. It cuts
// at the end of a line when it can, so as not to leave half of a link.
func truncateBy(s string, limit int, size func(rune) int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")

	room := limit
	for _, r := range truncated {
		room -= size(r)
	}

	end, length := 0, 0
	for i, r := range s {
		length += size(r)
		if length <= room {
			end = i + utf8.RuneLen(r)
		}
	}
	if length <= limit {
		return s
	}

	s = s[:end]
	if i := strings.LastIndex(s, "\n"); i > 0 {
		s = s[:i+1]
	}
	return s + truncated
}

// SingleLine turns what comes from a report, such as a title, into a single line, so that
// it cannot pass for another part of the message.
func SingleLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}

// Plural counts n things called singular.
func Plural(n int, singular string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, singular)
	}
	return fmt.Sprintf("%d %ss", n, singular)
}
