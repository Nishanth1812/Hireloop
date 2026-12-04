package resume

import (
	"strings"
	"testing"
)

// U+212A KELVIN SIGN lowercases to one ASCII byte, so a Unicode-lowercased copy
// of the input has different offsets. Script skipping must use the original bytes.
func TestExtractJobHTMLSkipsScriptAfterCaseFoldingLengthChange(t *testing.T) {
	kelvin := strings.Repeat("\u212A", 8)
	got := extractJobHTML(kelvin + `<script>secret</script><p>Engineer</p>`)
	if want := kelvin + " Engineer"; got != want {
		t.Fatalf("extracted text = %q, want %q", got, want)
	}
	if got := extractJobHTML(kelvin + `<script>`); got != kelvin {
		t.Fatalf("unclosed script text = %q, want %q", got, kelvin)
	}
}
