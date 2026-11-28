// Package intake owns manual paste/text intake and the minimal evidence it
// leaves behind. It is deliberately capture-only: nothing here matches an
// application, changes a stage, creates a task or schedules a reminder. Those
// decisions belong to later Phase 2 increments and always require user review.
//
// All input is untrusted text. Parsing uses only the standard library, keeps
// every field bounded, never fetches URLs, never processes attachments, and
// stores a short sanitized excerpt rather than the raw message. The owner is
// supplied by the authenticated HTTP layer and is never read from the body.
package intake

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// SourceTypePaste and SourceTypeUpload are the only accepted origins. A
	// forwarded-alias source is a later increment and must be added explicitly.
	SourceTypePaste  = "paste"
	SourceTypeUpload = "upload"

	// SourceKindEmail means headers were present and parsed; SourceKindText
	// means the whole submission was treated as plain text.
	SourceKindEmail = "email"
	SourceKindText  = "text"

	// Review states are set only by an explicit user action on a proposal.
	// Capture never advances one, and approval/dismissal never overwrites a
	// decision already recorded.
	ReviewCaptured  = "CAPTURED"
	ReviewVerified  = "SOURCE_VERIFIED_BY_USER"
	ReviewDismissed = "DISMISSED"

	// MaxContentBytes is the authoritative bound on the submitted text. The
	// JSON envelope is bounded separately at the HTTP layer.
	MaxContentBytes = 100 << 10
	// MaxExcerptBytes keeps the stored excerpt at or below 2 KB.
	MaxExcerptBytes = 2 << 10
	// MaxHeaderBytes bounds each captured header value.
	MaxHeaderBytes = 500
	// MaxFileNameBytes bounds the optional upload filename.
	MaxFileNameBytes = 200
	// MaxListLimit bounds a recent-evidence read.
	MaxListLimit     = 50
	DefaultListLimit = 20

	// MaxMIMEDepth and MaxMIMOParts bound recursive multipart work. A message
	// that nests deeper or carries more parts is ambiguous input and is
	// rejected rather than parsed partially.
	MaxMIMEDepth = 4
	MaxMIMOParts = 64

	// RetentionWindow is the raw-evidence retention: seven days from capture.
	// Reads filter expired rows; physical deletion is performed by
	// cleanup_intake_evidence_retention() when the worker runs.
	RetentionWindow = 7 * 24 * time.Hour
)

var (
	// ErrInvalid marks input the caller can fix and resubmit.
	ErrInvalid = errors.New("intake: invalid input")
	// ErrTooLarge marks input over the 100 KB bound.
	ErrTooLarge = errors.New("intake: content exceeds the size limit")
)

// Input is the wire shape accepted by POST /api/intake/evidence. Unknown JSON
// fields are rejected by the HTTP decoder, so a client cannot name an owner.
type Input struct {
	Content    string `json:"content"`
	SourceType string `json:"source_type"`
	FileName   string `json:"file_name,omitempty"`
}

// Normalized validates the input and returns the canonical text used for
// parsing and hashing. Newlines are unified before any header or body work so
// a CRLF .eml and an LF paste with the same content produce the same digest.
func (in Input) Normalized() (string, error) {
	switch in.SourceType {
	case SourceTypePaste, SourceTypeUpload:
	default:
		return "", ErrInvalid
	}
	fileName := cleanField(in.FileName)
	if len(fileName) > MaxFileNameBytes {
		return "", ErrInvalid
	}
	content := normalizeNewlines(in.Content)
	content = strings.TrimSpace(content)
	if content == "" {
		return "", ErrInvalid
	}
	if len(content) > MaxContentBytes {
		return "", ErrTooLarge
	}
	return content, nil
}

// Metadata is the small, non-sensitive description stored beside the excerpt.
// It records that attachments were noticed but never opened or stored.
type Metadata struct {
	SourceKind         string `json:"source_kind"`
	FileName           string `json:"file_name"`
	AttachmentsIgnored bool   `json:"attachments_ignored"`
}

// Evidence is the owner-scoped capture returned to the UI and included in an
// account export. OwnerID is storage-only and never serialized. No raw message
// body is retained: the excerpt is sanitized, bounded plain text.
type Evidence struct {
	ID             string   `json:"id"`
	SourceType     string   `json:"source_type"`
	Subject        string   `json:"subject"`
	FromAddress    string   `json:"from_address"`
	DateHeader     string   `json:"date_header"`
	MessageID      string   `json:"message_id"`
	Excerpt        string   `json:"excerpt"`
	ContentHash    string   `json:"content_hash"`
	Metadata       Metadata `json:"metadata"`
	RetentionUntil string   `json:"retention_until"`
	CreatedAt      string   `json:"created_at"`
	ReviewStatus   string   `json:"review_status"`
	OwnerID        string   `json:"-"`
}

// Parse turns bounded input into evidence. now is supplied by the caller so
// retention and timestamps are deterministic in tests.
func Parse(in Input, now time.Time) (Evidence, error) {
	content, err := in.Normalized()
	if err != nil {
		return Evidence{}, err
	}

	headers, body, kind := splitMessage(content)
	plain, attachments, err := extractBody(headers, body)
	if err != nil {
		return Evidence{}, err
	}
	text := cleanText(plain)
	if text == "" {
		return Evidence{}, ErrInvalid
	}
	excerpt := truncateBytes(text, MaxExcerptBytes)
	if excerpt == "" {
		return Evidence{}, ErrInvalid
	}

	sum := sha256.Sum256([]byte(text))
	stamp := now.UTC()
	return Evidence{
		SourceType:  in.SourceType,
		Subject:     headerValue(headers, "Subject"),
		FromAddress: headerValue(headers, "From"),
		DateHeader:  headerValue(headers, "Date"),
		MessageID:   headerValue(headers, "Message-ID"),
		Excerpt:     excerpt,
		ContentHash: hex.EncodeToString(sum[:]),
		Metadata: Metadata{
			SourceKind:         kind,
			FileName:           cleanField(in.FileName),
			AttachmentsIgnored: attachments,
		},
		RetentionUntil: stamp.Add(RetentionWindow).Format(time.RFC3339),
		CreatedAt:      stamp.Format(time.RFC3339),
		ReviewStatus:   ReviewCaptured,
	}, nil
}

const (
	dedupeMessageIDPrefix = "message-id:"
	dedupeContentPrefix   = "content:"
	// dedupeSeparator is ASCII unit separator. cleanField() removes control
	// characters from stored headers, so it cannot occur inside a field. The
	// same separator is used by migration 025's backfill.
	dedupeSeparator = "\x1f"
)

// DedupeKey returns a stable identity for a capture. Owner scoping is supplied
// by the (user_id, dedupe_key) unique index: the digest deliberately contains
// no owner, so the same text from two owners can never collide, and no
// transport-only detail (Date, relay headers, source type, filename) changes
// the key. A normalized provider Message-ID wins, because it survives copies
// that only rewrite envelope identifiers; without one the fallback digests the
// normalized subject, from address and the already-computed content hash.
// Nothing here stores a message body or introduces PII beyond what Evidence
// already holds.
func DedupeKey(evidence Evidence) string {
	canonical := dedupeKeyCanonical(evidence)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}

func dedupeKeyCanonical(evidence Evidence) string {
	if messageID := normalizeMessageID(evidence.MessageID); messageID != "" {
		return dedupeMessageIDPrefix + messageID
	}
	return dedupeContentPrefix +
		strings.ToLower(cleanField(evidence.Subject)) + dedupeSeparator +
		strings.ToLower(cleanField(evidence.FromAddress)) + dedupeSeparator +
		evidence.ContentHash
}

// normalizeMessageID strips the RFC 5322 angle brackets, surrounding space and
// case differences. Those are transport decorations, not part of the provider
// identity, and must not split retries into two captures.
func normalizeMessageID(value string) string {
	return strings.ToLower(strings.TrimSpace(strings.Trim(cleanField(value), "<>")))
}

// splitMessage separates a real RFC 5322 header block from the body. A pasted
// note that happens to contain a colon is never mistaken for an email: at
// least one recognized mail header must appear before the first blank line.
func splitMessage(content string) (textproto.MIMEHeader, string, string) {
	blank := strings.Index(content, "\n\n")
	if blank < 0 {
		return textproto.MIMEHeader{}, content, SourceKindText
	}
	block := content[:blank]
	body := content[blank+2:]

	raw := textproto.NewReader(bufio.NewReader(strings.NewReader(block + "\n")))
	headers, err := raw.ReadMIMEHeader()
	// ReadMIMEHeader returns io.EOF when the block ends without a blank line,
	// but still returns every header it read. Any other error means the block
	// was not a usable header section.
	if (err != nil && !errors.Is(err, io.EOF)) || !hasMailHeader(headers) {
		return textproto.MIMEHeader{}, content, SourceKindText
	}
	return headers, body, SourceKindEmail
}

func hasMailHeader(h textproto.MIMEHeader) bool {
	for _, key := range []string{"From", "Subject", "Date", "Message-ID", "MIME-Version", "Content-Type", "Content-Transfer-Encoding", "To", "Reply-To"} {
		if h.Get(key) != "" {
			return true
		}
	}
	return false
}

func headerValue(h textproto.MIMEHeader, key string) string {
	value := strings.TrimSpace(h.Get(key))
	if value == "" {
		return ""
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(value)
	if err != nil {
		// An unknown charset is not a reason to reject the capture; keep the
		// original bounded value and let the reviewer judge it.
		decoded = value
	}
	return truncateBytes(cleanField(decoded), MaxHeaderBytes)
}

// extractBody returns bounded, sanitized plain text from a message body.
// Multipart readers expose part headers only; attachment bytes are never read.
func extractBody(headers textproto.MIMEHeader, body string) (string, bool, error) {
	return (&mimeExtractor{}).extract(headers, body, 0)
}

// mimeExtractor carries the part budget across recursive multipart levels so
// a deeply nested or part-heavy message cannot make parsing unbounded.
type mimeExtractor struct {
	parts int
}

// extract decodes one MIME entity. depth counts enclosing multipart levels.
// Ambiguous or unsupported MIME at the root fails closed; a malformed part
// deeper in a message is skipped so earlier valid text survives.
func (e *mimeExtractor) extract(headers textproto.MIMEHeader, body string, depth int) (string, bool, error) {
	contentType := headers.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		if strings.TrimSpace(contentType) != "" {
			return "", false, ErrInvalid
		}
		mediaType = "text/plain"
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		if depth >= MaxMIMEDepth {
			return "", false, ErrInvalid
		}
		return e.multipart(body, params["boundary"], depth)
	}
	// A non-text entity has no body text to capture. It is reported so the
	// metadata never pretends every non-text part was identified as a file.
	if mediaType != "text/plain" && mediaType != "text/html" {
		return "", true, nil
	}
	text, err := decodeText(strings.NewReader(body), headers.Get("Content-Transfer-Encoding"), contentType)
	if err != nil {
		return "", false, err
	}
	if mediaType == "text/html" {
		text = sanitizeHTML(text)
	}
	return text, false, nil
}

func (e *mimeExtractor) multipart(body, boundary string, depth int) (string, bool, error) {
	if boundary == "" {
		return "", false, ErrInvalid
	}
	reader := multipart.NewReader(strings.NewReader(body), boundary)
	plain := ""
	htmlPart := ""
	attachments := false
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// A broken later boundary must not discard text already extracted.
			return firstText(plain, htmlPart), attachments, nil
		}
		e.parts++
		if e.parts > MaxMIMOParts {
			_ = part.Close()
			return "", attachments, ErrInvalid
		}
		filename := part.FileName()
		disposition, _, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if strings.EqualFold(disposition, "attachment") || filename != "" {
			attachments = true
			_ = part.Close()
			continue
		}

		partContentType := part.Header.Get("Content-Type")
		partType, _, partErr := mime.ParseMediaType(partContentType)
		if strings.TrimSpace(partContentType) != "" && partErr != nil {
			// Ambiguous part header: skip it rather than guess its type.
			attachments = true
			_ = part.Close()
			continue
		}
		if partErr != nil || partType == "" {
			partType = "text/plain"
		}
		if strings.HasPrefix(partType, "multipart/") {
			nested, readErr := io.ReadAll(io.LimitReader(part, MaxContentBytes+1))
			_ = part.Close()
			if readErr != nil {
				attachments = true
				continue
			}
			if len(nested) > MaxContentBytes {
				return "", attachments, ErrTooLarge
			}
			text, nestedAttachments, extractErr := e.extract(part.Header, string(nested), depth+1)
			if extractErr != nil {
				attachments = true
				continue
			}
			if nestedAttachments {
				attachments = true
			}
			if text != "" && plain == "" {
				plain = text
			}
			continue
		}
		if partType != "text/plain" && partType != "text/html" {
			// Per MIME this is body content, not a labelled file, but it is
			// not text either. Record that content was present and never read
			// or store its bytes.
			attachments = true
			_ = part.Close()
			continue
		}
		text, decodeErr := decodeText(part, part.Header.Get("Content-Transfer-Encoding"), partContentType)
		_ = part.Close()
		if decodeErr != nil {
			// A malformed or unsupported later part must not discard valid
			// text found earlier; skip it and record that content was present.
			attachments = true
			continue
		}
		if partType == "text/html" {
			if htmlPart == "" {
				htmlPart = sanitizeHTML(text)
			}
			continue
		}
		if plain == "" {
			plain = text
		}
	}
	return firstText(plain, htmlPart), attachments, nil
}

func firstText(plain, htmlPart string) string {
	if plain != "" {
		return plain
	}
	return htmlPart
}

// decodeText applies transfer and charset decoding and returns valid UTF-8.
// Unsupported charsets and byte sequences that are invalid for the declared
// charset are rejected: silently dropping bytes can change what a reviewer
// sees. An absent charset defaults to UTF-8, the modern email convention.
func decodeText(reader io.Reader, encoding, contentType string) (string, error) {
	raw, err := decodeTransfer(reader, encoding)
	if err != nil {
		return "", err
	}
	var params map[string]string
	if strings.TrimSpace(contentType) != "" {
		if _, params, err = mime.ParseMediaType(contentType); err != nil {
			return "", ErrInvalid
		}
	}
	charset := strings.ToLower(strings.TrimSpace(params["charset"]))
	if charset == "" {
		charset = "utf-8"
	}
	switch charset {
	case "utf-8", "utf8":
		if !utf8.Valid(raw) {
			return "", ErrInvalid
		}
		return string(raw), nil
	case "us-ascii", "ascii":
		for _, b := range raw {
			if b > 0x7f {
				return "", ErrInvalid
			}
		}
		return string(raw), nil
	case "iso-8859-1", "latin1", "l1":
		return decodeLatin1(raw), nil
	case "windows-1252", "cp1252":
		return decodeWindows1252(raw)
	default:
		return "", ErrInvalid
	}
}

func decodeLatin1(raw []byte) string {
	decoded := make([]rune, 0, len(raw))
	for _, b := range raw {
		decoded = append(decoded, rune(b))
	}
	return string(decoded)
}

// windows1252High maps the 0x80-0x9F range; -1 marks an undefined byte that
// must fail closed instead of being replaced or dropped.
var windows1252High = [32]rune{
	0x20AC, -1, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, -1, 0x017D, -1,
	-1, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, -1, 0x017E, 0x0178,
}

func decodeWindows1252(raw []byte) (string, error) {
	var builder strings.Builder
	builder.Grow(len(raw))
	for _, b := range raw {
		if b < 0x80 {
			builder.WriteRune(rune(b))
			continue
		}
		r := windows1252High[b-0x80]
		if r < 0 {
			return "", ErrInvalid
		}
		builder.WriteRune(r)
	}
	return builder.String(), nil
}

func decodeTransfer(reader io.Reader, encoding string) ([]byte, error) {
	limited := io.LimitReader(reader, MaxContentBytes+1)
	var decoded io.Reader = limited
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "quoted-printable":
		decoded = quotedprintable.NewReader(limited)
	case "base64":
		decoded = base64.NewDecoder(base64.StdEncoding, limited)
	}
	out, err := io.ReadAll(io.LimitReader(decoded, MaxContentBytes+1))
	if err != nil {
		// Bad base64/quoted-printable is submitted data the caller can fix,
		// never a server failure.
		return nil, ErrInvalid
	}
	if len(out) > MaxContentBytes {
		return nil, ErrTooLarge
	}
	return out, nil
}

var (
	scriptBlock   = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`)
	styleBlock    = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`)
	htmlComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	unclosedBlock = regexp.MustCompile(`(?is)<\s*/?\s*(script|style)\b[^>]*>.*$`)
	anyTag        = regexp.MustCompile(`(?s)<[^>]*>`)
	blankRun      = regexp.MustCompile(`\n{3,}`)
)

// sanitizeHTML drops scripts, styles, comments and every tag (including remote
// images and anchor hrefs) while keeping anchor text. Entities are decoded
// before tag removal so an encoded <script> cannot become a tag afterwards.
// The result is stored and rendered as text, never as markup.
func sanitizeHTML(value string) string {
	value = html.UnescapeString(value)
	value = scriptBlock.ReplaceAllString(value, " ")
	value = styleBlock.ReplaceAllString(value, " ")
	value = htmlComment.ReplaceAllString(value, " ")
	value = unclosedBlock.ReplaceAllString(value, " ")
	value = anyTag.ReplaceAllString(value, " ")
	return value
}

func cleanText(value string) string {
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r == '\n' || r == '\t':
			builder.WriteRune(r)
		case unicode.IsControl(r):
			// Drop control characters, including NUL and ANSI escapes.
		default:
			builder.WriteRune(r)
		}
	}
	out := blankRun.ReplaceAllString(builder.String(), "\n\n")
	return strings.TrimSpace(out)
}

func cleanField(value string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value))
}

func normalizeNewlines(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(value, "\r", "\n")
}

// truncateBytes cuts at a rune boundary so the stored text stays valid UTF-8.
func truncateBytes(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	var builder strings.Builder
	for _, r := range value {
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		if builder.Len()+size > limit {
			break
		}
		builder.WriteRune(r)
	}
	return strings.TrimRight(builder.String(), " \t\n")
}
