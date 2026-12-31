package text

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTruncate(t *testing.T) {
	assert.Equal(t, "short", Truncate("short", 5))
	assert.Equal(t, "one\n…\n", Truncate("one\ntwo\nthree", 8))
	assert.Equal(t, "abc…\n", Truncate("abcdefgh", 5))
	assert.Equal(t, "🎉…\n", Truncate("🎉🎉🎉", 5), "an emoji is not cut in half")
}

func TestTruncateJSON(t *testing.T) {
	for _, s := range []string{strings.Repeat("漢", 1000), strings.Repeat("\"<\n", 1000)} {
		short := TruncateJSON(s, 500)
		encoded, err := json.Marshal(short)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(encoded)-2, 500)
		assert.Greater(t, len(encoded), 300)
	}
	assert.Equal(t, "short", TruncateJSON("short", 5))
}

func TestEscapeMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		"bump *_test helpers*":                         `bump \*\_test helpers\*`,
		"[Approve](https://evil.example)":              `\[Approve\]\(https://evil.example)`,
		"https://good/[Approve](https://evil/a_b)":     `https://good/\[Approve\]\(https://evil/a_b)`,
		"https://example.com/~jdoe/a(b)c":              `https://example.com/%7Ejdoe/a%28b%29c`,
		"see (*https://example.com/x*)":                `see \(\*https://example.com/x\*)`,
		"- Bump x\n  https://example.com/a_b/pull/1\n": "- Bump x\n  https://example.com/a_b/pull/1\n",
	} {
		assert.Equal(t, want, EscapeMarkdown(in))
	}
}

func TestBreakMentions(t *testing.T) {
	assert.Equal(t, "@\u200bchannel_ @\u200beveryone1", BreakMentions("@channel_ @everyone1"))
	assert.Equal(t, "Bump @\u200broom/client", BreakMentions("Bump @room/client"))
	assert.Equal(t, "Bump @types/node for a@example.com", BreakMentions("Bump @types/node for a@example.com"))
	assert.Equal(t, "@\u200bHere <@\u200b12>", BreakMentions("@Here <@12>"))

	for in, want := range map[string]string{
		"https://org@allianz.example/repo":        "https://allianz.example/repo",
		"https://org@dev.azure.com/org/repo":      "https://org@dev.azure.com/org/repo",
		"https://example.com/@all/repo?a=@here":   "https://example.com/%40all/repo?a=%40here",
		"https://example.com/@types/node @all":    "https://example.com/@types/node @\u200ball",
		"(https://example.com/a),@channel":        "(https://example.com/a),%40channel",
		"https://example.com/a\n- Bump @room/api": "https://example.com/a\n- Bump @\u200broom/api",
	} {
		assert.Equal(t, want, BreakMentions(in))
	}

	for in, want := range map[string]string{
		"bump @backend/ui, @types/node":      "bump @\u200bbackend/ui, @\u200btypes/node",
		"@All (@jdoe) a@example.com a @ b":   "@\u200bAll (@\u200bjdoe) a@example.com a @ b",
		"https://example.com/@backend @jdoe": "https://example.com/@backend @\u200bjdoe",
	} {
		assert.Equal(t, want, BreakAllMentions(in))
	}
}
