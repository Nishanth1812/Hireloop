package resume

import (
	"strings"
	"testing"
)

func TestJobSnapshotPaste(t *testing.T) {
	s, err := NewJobSnapshotText("  Go\x00 developer\r\nremote  ")
	if err != nil || s.Text != "Go developer\nremote" || s.CharCount != 19 || len(s.ContentHash) != 64 {
		t.Fatalf("snapshot = %#v, %v", s, err)
	}
	if _, err := NewJobSnapshotText(strings.Repeat("x", MaxJobPasteBytes+1)); err == nil {
		t.Fatal("oversized paste accepted")
	}
	if _, err := NewJobSnapshotText("\x00 \n"); err == nil {
		t.Fatal("empty paste accepted")
	}
}
