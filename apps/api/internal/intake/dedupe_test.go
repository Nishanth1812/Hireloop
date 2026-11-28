package intake

import (
	"regexp"
	"strings"
	"testing"
)

var hexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestDedupeKeyPrefersNormalizedMessageID(t *testing.T) {
	base := Evidence{
		Subject:     "Interview Invitation",
		FromAddress: "recruiter@example.test",
		ContentHash: strings.Repeat("a", 64),
		MessageID:   "<ABC.123@Mail.Example.TEST>",
	}
	want := DedupeKey(base)
	if !hexDigest.MatchString(want) {
		t.Fatalf("dedupe key = %q, want a 64-hex digest", want)
	}

	// Angle brackets, case, surrounding whitespace and transport-only headers
	// are decorations of the same provider message.
	for _, tc := range []struct {
		name string
		edit func(*Evidence)
	}{
		{"bare message id", func(e *Evidence) { e.MessageID = "abc.123@mail.example.test" }},
		{"whitespace", func(e *Evidence) { e.MessageID = "  <abc.123@mail.example.test>  " }},
		{"mixed case", func(e *Evidence) { e.MessageID = "<aBc.123@MAIL.example.test>" }},
		{"different date", func(e *Evidence) { e.DateHeader = "Tue, 3 Jan 2026 10:00:00 +0000" }},
		{"different source", func(e *Evidence) { e.SourceType = SourceTypeUpload }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := base
			tc.edit(&copy)
			if got := DedupeKey(copy); got != want {
				t.Fatalf("key changed by transport detail: %q vs %q", got, want)
			}
		})
	}

	different := base
	different.MessageID = "<other@mail.example.test>"
	if got := DedupeKey(different); got == want {
		t.Fatal("two different Message-IDs produced the same key")
	}
}

func TestDedupeKeyFallsBackToHeadersAndContent(t *testing.T) {
	base := Evidence{
		Subject:     "Interview Invitation",
		FromAddress: "Recruiter <recruiter@example.test>",
		ContentHash: strings.Repeat("b", 64),
	}
	want := DedupeKey(base)

	// No Message-ID: the key is derived only from normalized subject, from and
	// the already-computed content hash. Transport and capture metadata never
	// enter it.
	for _, tc := range []struct {
		name string
		edit func(*Evidence)
	}{
		{"subject case", func(e *Evidence) { e.Subject = "interview invitation" }},
		{"from case", func(e *Evidence) { e.FromAddress = "RECRUITER <RECRUITER@EXAMPLE.TEST>" }},
		{"header padding", func(e *Evidence) { e.Subject = "\tInterview Invitation  " }},
		{"date", func(e *Evidence) { e.DateHeader = "Mon, 2 Jan 2026 10:00:00 +0000" }},
		{"source", func(e *Evidence) { e.SourceType = SourceTypePaste }},
		{"excerpt", func(e *Evidence) { e.Excerpt = "a different bounded excerpt" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := base
			tc.edit(&copy)
			if got := DedupeKey(copy); got != want {
				t.Fatalf("key changed by %s: %q vs %q", tc.name, got, want)
			}
		})
	}

	for _, tc := range []struct {
		name string
		edit func(*Evidence)
	}{
		{"subject", func(e *Evidence) { e.Subject = "Different interview" }},
		{"from", func(e *Evidence) { e.FromAddress = "other@example.test" }},
		{"content", func(e *Evidence) { e.ContentHash = strings.Repeat("c", 64) }},
	} {
		t.Run("different "+tc.name, func(t *testing.T) {
			copy := base
			tc.edit(&copy)
			if got := DedupeKey(copy); got == want {
				t.Fatalf("key unchanged after changing %s", tc.name)
			}
		})
	}
}

func TestDedupeKeyFollowsParsedContentAcrossNewlines(t *testing.T) {
	crlf := parse(t, "Subject: Hi\r\nFrom: a@example.test\r\n\r\nSame body.", SourceTypePaste, "")
	lf := parse(t, "Subject: Hi\nFrom: a@example.test\n\nSame body.", SourceTypeUpload, "other.eml")
	if crlf.ContentHash != lf.ContentHash {
		t.Fatalf("content hashes differ: %q vs %q", crlf.ContentHash, lf.ContentHash)
	}
	if got, want := DedupeKey(crlf), DedupeKey(lf); got != want {
		t.Fatalf("retry with different newline/source style got different keys: %q vs %q", got, want)
	}
}
