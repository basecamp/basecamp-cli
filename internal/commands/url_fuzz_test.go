package commands

import (
	"strings"
	"testing"

	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// FuzzURLPathParsing feeds arbitrary input to the URL adapter every command
// reads pasted URLs through.
func FuzzURLPathParsing(f *testing.F) {
	// Seed corpus with known URL patterns
	seeds := []string{
		// Valid Basecamp URLs
		"https://3.basecamp.com/0000123/buckets/456/messages/789",
		"https://3.basecamp.com/0000123/buckets/456/todos/789",
		"https://3.basecamp.com/0000123/buckets/456/card_tables/cards/789",
		"https://3.basecamp.com/0000123/buckets/456/card_tables/columns/789",
		"https://3.basecamp.com/0000123/buckets/456/card_tables/lists/789",
		"https://3.basecamp.com/0000123/buckets/456/card_tables/steps/789",
		"https://3.basecamp.com/0000123/projects/456",
		"https://3.basecamp.com/0000123",
		// With fragments
		"https://3.basecamp.com/0000123/buckets/456/messages/789#__recording_111",
		"https://3.basecamp.com/0000123/buckets/456/messages/789#111",
		// Type list URLs
		"https://3.basecamp.com/0000123/buckets/456/messages/",
		"https://3.basecamp.com/0000123/buckets/456/todos",
		// Edge cases
		"",
		"not-a-url",
		"https://example.com/123/buckets/456",
		"https://3.basecamp.com/",
		"https://3.basecamp.com/abc/buckets/def/messages/ghi",
		// Potentially malicious patterns
		"https://3.basecamp.com/../../../etc/passwd",
		"https://3.basecamp.com/0000123/buckets/456/messages/789?query=<script>",
		"https://3.basecamp.com/0000123#__recording_" + strings.Repeat("9", 1000),
	}

	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		// Resolve must not panic, and must either name something or refuse.
		parsed, err := urlarg.Resolve(raw)
		switch {
		case parsed != nil && err != nil:
			t.Fatalf("Resolve(%q) = %+v and %v; want one or the other", raw, parsed, err)
		case parsed != nil && parsed.RecordingID == "" && parsed.ProjectID == "" && parsed.PingID == "":
			t.Fatalf("Resolve(%q) = %+v; names no item or project", raw, parsed)
		case err != nil && !urlarg.IsURL(raw):
			t.Fatalf("Resolve(%q) refused a non-URL: %v", raw, err)
		}
	})
}
