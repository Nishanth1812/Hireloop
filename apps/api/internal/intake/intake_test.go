package intake

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)

func parse(t *testing.T, content, sourceType, fileName string) Evidence {
	t.Helper()
	evidence, err := Parse(Input{Content: content, SourceType: sourceType, FileName: fileName}, testNow)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return evidence
}

func TestPasteIntoPlainTextEvidence(t *testing.T) {
	evidence := parse(t, "Recruiter asked me to confirm the interview on Tuesday.", SourceTypePaste, "")
	if evidence.SourceType != SourceTypePaste || evidence.Metadata.SourceKind != SourceKindText {
		t.Fatalf("source = %q/%q", evidence.SourceType, evidence.Metadata.SourceKind)
	}
	if evidence.Subject != "" || evidence.FromAddress != "" || evidence.MessageID != "" {
		t.Fatalf("pasted text invented headers: %+v", evidence)
	}
	if evidence.Excerpt != "Recruiter asked me to confirm the interview on Tuesday." {
		t.Fatalf("excerpt = %q", evidence.Excerpt)
	}
	if evidence.ContentHash == "" || len(evidence.ContentHash) != 64 {
		t.Fatalf("content hash = %q", evidence.ContentHash)
	}
	if evidence.RetentionUntil != testNow.Add(7*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("retention = %q", evidence.RetentionUntil)
	}
	if evidence.CreatedAt != testNow.Format(time.RFC3339) {
		t.Fatalf("created = %q", evidence.CreatedAt)
	}
}

func TestEmailHeadersAndEncodedSubject(t *testing.T) {
	message := "From: Recruiter <recruiter@example.test>\r\n" +
		"Subject: =?UTF-8?Q?Interview_Invitation?=\r\n" +
		"Date: Mon, 2 Jan 2026 10:00:00 +0000\r\n" +
		"Message-ID: <abc@example.test>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Please confirm your slot."
	evidence := parse(t, message, SourceTypeUpload, "invite.eml")
	if evidence.Metadata.SourceKind != SourceKindEmail {
		t.Fatalf("source kind = %q", evidence.Metadata.SourceKind)
	}
	if evidence.Subject != "Interview Invitation" {
		t.Fatalf("subject = %q", evidence.Subject)
	}
	if evidence.FromAddress != "Recruiter <recruiter@example.test>" {
		t.Fatalf("from = %q", evidence.FromAddress)
	}
	if evidence.MessageID != "<abc@example.test>" || evidence.DateHeader == "" {
		t.Fatalf("headers = %q / %q", evidence.MessageID, evidence.DateHeader)
	}
	if evidence.Excerpt != "Please confirm your slot." {
		t.Fatalf("excerpt = %q", evidence.Excerpt)
	}
	if evidence.Metadata.FileName != "invite.eml" || evidence.Metadata.AttachmentsIgnored {
		t.Fatalf("metadata = %+v", evidence.Metadata)
	}
}

func TestHTMLIsReducedToSafeText(t *testing.T) {
	message := "Subject: Update\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		`<html><head><script>alert('xss')</script><style>p{color:red}</style></head>` +
		`<body><p>Hello &amp; welcome</p><a href="https://tracker.example/apply">Apply here</a>` +
		`<img src="https://pixel.example/track.gif"></body></html>`
	evidence := parse(t, message, SourceTypePaste, "")
	for _, forbidden := range []string{"alert", "https://", "<", "color:red"} {
		if strings.Contains(evidence.Excerpt, forbidden) {
			t.Errorf("excerpt kept %q: %q", forbidden, evidence.Excerpt)
		}
	}
	for _, wanted := range []string{"Hello & welcome", "Apply here"} {
		if !strings.Contains(evidence.Excerpt, wanted) {
			t.Errorf("excerpt lost %q: %q", wanted, evidence.Excerpt)
		}
	}
}

func TestMultipartIgnoresAttachments(t *testing.T) {
	message := "From: recruiter@example.test\r\nSubject: Interview\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"bnd\"\r\n\r\n" +
		"--bnd\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nPlease join the call.\r\n" +
		"--bnd\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"cv.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\nJVBERi0xLjQ=\r\n" +
		"--bnd--\r\n"
	evidence := parse(t, message, SourceTypeUpload, "forward.eml")
	if evidence.Excerpt != "Please join the call." {
		t.Fatalf("excerpt = %q", evidence.Excerpt)
	}
	if !evidence.Metadata.AttachmentsIgnored {
		t.Fatal("attachment presence was not recorded")
	}
	if strings.Contains(evidence.Excerpt, "JVBERi0xLjQ=") {
		t.Fatal("attachment bytes leaked into the excerpt")
	}
}

func TestTransferEncodings(t *testing.T) {
	qp := "Content-Transfer-Encoding: quoted-printable\r\n\r\nLine one=3D with equals"
	if got := parse(t, qp, SourceTypePaste, "").Excerpt; got != "Line one= with equals" {
		t.Fatalf("quoted-printable excerpt = %q", got)
	}
	b64 := "Content-Transfer-Encoding: base64\r\n\r\nSGVsbG8gYmFzZTY0"
	if got := parse(t, b64, SourceTypePaste, "").Excerpt; got != "Hello base64" {
		t.Fatalf("base64 excerpt = %q", got)
	}
}

func TestExcerptAndHeadersAreBounded(t *testing.T) {
	long := strings.Repeat("a", 5000)
	evidence := parse(t, long, SourceTypePaste, "")
	if len(evidence.Excerpt) != MaxExcerptBytes {
		t.Fatalf("excerpt bytes = %d, want %d", len(evidence.Excerpt), MaxExcerptBytes)
	}

	message := "Subject: " + strings.Repeat("x", 900) + "\r\n\r\nbody"
	evidence = parse(t, message, SourceTypePaste, "")
	if len(evidence.Subject) != MaxHeaderBytes {
		t.Fatalf("subject bytes = %d, want %d", len(evidence.Subject), MaxHeaderBytes)
	}
}

func TestControlCharactersAreRemoved(t *testing.T) {
	evidence := parse(t, "hello\x00world\x1b[31m\u009b", SourceTypePaste, "")
	if strings.ContainsAny(evidence.Excerpt, "\x00\x1b\u009b") {
		t.Fatalf("control characters survived: %q", evidence.Excerpt)
	}
}

func TestNewlinesDoNotChangeContentHash(t *testing.T) {
	crlf := parse(t, "Subject: Hi\r\n\r\nLine one\r\nLine two", SourceTypePaste, "")
	lf := parse(t, "Subject: Hi\n\nLine one\nLine two", SourceTypePaste, "")
	if crlf.ContentHash != lf.ContentHash {
		t.Fatalf("hash differs by newline style: %q vs %q", crlf.ContentHash, lf.ContentHash)
	}
}

func TestNestedMultipartAlternativeIsExtracted(t *testing.T) {
	message := "From: recruiter@example.test\nSubject: Interview\nMIME-Version: 1.0\n" +
		"Content-Type: multipart/mixed; boundary=\"outer\"\n\n" +
		"--outer\nContent-Type: multipart/alternative; boundary=\"inner\"\n\n" +
		"--inner\nContent-Type: text/plain; charset=utf-8\n\nNested plain body.\n" +
		"--inner\nContent-Type: text/html; charset=utf-8\n\n<html><b>Ignored html</b></html>\n" +
		"--inner--\n--outer--\n"
	evidence := parse(t, message, SourceTypeUpload, "forward.eml")
	if evidence.Excerpt != "Nested plain body." {
		t.Fatalf("excerpt = %q", evidence.Excerpt)
	}
	if evidence.Metadata.AttachmentsIgnored {
		t.Fatal("nested text parts were reported as attachments")
	}
}

func TestMalformedLaterPartKeepsEarlierText(t *testing.T) {
	message := "Content-Type: multipart/mixed; boundary=\"b\"\n\n" +
		"--b\nContent-Type: text/plain; charset=utf-8\n\nGood first part.\n" +
		"--b\nContent-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: base64\n\nnot base64!!!\n" +
		"--b--\n"
	evidence := parse(t, message, SourceTypePaste, "")
	if evidence.Excerpt != "Good first part." {
		t.Fatalf("excerpt = %q", evidence.Excerpt)
	}
	if !evidence.Metadata.AttachmentsIgnored {
		t.Fatal("a skipped malformed part was not recorded")
	}
}

func TestEncodedHTMLTagsAreSanitized(t *testing.T) {
	message := "Subject: Update\nContent-Type: text/html; charset=utf-8\n\n" +
		"&lt;script&gt;alert('xss')&lt;/script&gt;" +
		"&lt;img src=x onerror=alert(1)&gt;Hello &amp; welcome"
	evidence := parse(t, message, SourceTypePaste, "")
	for _, forbidden := range []string{"alert", "<", ">", "onerror"} {
		if strings.Contains(evidence.Excerpt, forbidden) {
			t.Errorf("excerpt kept %q: %q", forbidden, evidence.Excerpt)
		}
	}
	if !strings.Contains(evidence.Excerpt, "Hello & welcome") {
		t.Errorf("excerpt lost decoded text: %q", evidence.Excerpt)
	}
}

func TestDeclaredCharsetsAreDecoded(t *testing.T) {
	latin1 := "Content-Type: text/plain; charset=iso-8859-1\n\ncaf\xe9"
	if got := parse(t, latin1, SourceTypePaste, "").Excerpt; got != "café" {
		t.Fatalf("latin-1 excerpt = %q", got)
	}
	windows := "Content-Type: text/plain; charset=windows-1252\n\n\x80uro"
	if got := parse(t, windows, SourceTypePaste, "").Excerpt; got != "€uro" {
		t.Fatalf("windows-1252 excerpt = %q", got)
	}
}

func TestUnsupportedCharsetAndInvalidBytesFailClosed(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"unsupported charset", "Content-Type: text/plain; charset=koi8-r\n\nhello"},
		{"invalid utf-8", "Content-Type: text/plain; charset=utf-8\n\n\xff\xfe"},
		{"invalid default charset", "plain \xff text"},
		{"invalid us-ascii", "Content-Type: text/plain; charset=us-ascii\n\n\xe9"},
		{"undefined windows-1252 byte", "Content-Type: text/plain; charset=windows-1252\n\n\x81"},
		{"ambiguous content type", "Content-Type: text/plain; charset\n\nhello"},
		{"multipart without boundary", "Subject: s\nContent-Type: multipart/mixed\n\nbody"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(Input{Content: tc.content, SourceType: SourceTypePaste}, testNow); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func nestedMIME(levels int) string {
	boundary := func(i int) string { return fmt.Sprintf("b%d", i) }
	entity := func(contentType, body string) string {
		return "Content-Type: " + contentType + "\n\n" + body
	}
	inner := entity("text/plain; charset=utf-8", "Deep body.\n")
	for i := levels - 1; i > 0; i-- {
		inner = entity("multipart/mixed; boundary=\""+boundary(i)+"\"",
			"--"+boundary(i)+"\n"+inner+"--"+boundary(i)+"--\n")
	}
	return entity("multipart/mixed; boundary=\""+boundary(0)+"\"",
		"--"+boundary(0)+"\n"+inner+"--"+boundary(0)+"--\n")
}

func TestMIMENestingAndPartsAreBounded(t *testing.T) {
	if got := parse(t, nestedMIME(MaxMIMEDepth), SourceTypePaste, "").Excerpt; got != "Deep body." {
		t.Fatalf("deep excerpt = %q", got)
	}
	if _, err := Parse(Input{Content: nestedMIME(MaxMIMEDepth + 1), SourceType: SourceTypePaste}, testNow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over-nested err = %v, want ErrInvalid", err)
	}

	var many strings.Builder
	many.WriteString("Content-Type: multipart/mixed; boundary=\"p\"\n\n")
	for i := 0; i <= MaxMIMOParts; i++ {
		many.WriteString("--p\nContent-Type: text/plain; charset=utf-8\n\nx\n")
	}
	many.WriteString("--p--\n")
	if _, err := Parse(Input{Content: many.String(), SourceType: SourceTypePaste}, testNow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many parts err = %v, want ErrInvalid", err)
	}
}

func TestUnlabelledBinaryPartIsRecorded(t *testing.T) {
	message := "Content-Type: multipart/mixed; boundary=\"b\"\n\n" +
		"--b\nContent-Type: text/plain; charset=utf-8\n\nVisible text.\n" +
		"--b\nContent-Type: application/octet-stream\n\nbinary\n" +
		"--b--\n"
	evidence := parse(t, message, SourceTypePaste, "")
	if evidence.Excerpt != "Visible text." {
		t.Fatalf("excerpt = %q", evidence.Excerpt)
	}
	if !evidence.Metadata.AttachmentsIgnored {
		t.Fatal("non-text part was not recorded")
	}
}

func TestInvalidInputs(t *testing.T) {
	cases := []struct {
		name  string
		input Input
		want  error
	}{
		{"empty", Input{Content: "   ", SourceType: SourceTypePaste}, ErrInvalid},
		{"unknown source", Input{Content: "hello", SourceType: "forward"}, ErrInvalid},
		{"long filename", Input{Content: "hello", SourceType: SourceTypeUpload, FileName: strings.Repeat("f", MaxFileNameBytes+1)}, ErrInvalid},
		{"too large", Input{Content: strings.Repeat("x", MaxContentBytes+1), SourceType: SourceTypePaste}, ErrTooLarge},
		{"malformed base64", Input{Content: "Content-Transfer-Encoding: base64\n\nnot base64!!!", SourceType: SourceTypePaste}, ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.input, testNow)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
