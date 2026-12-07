package intake

import (
	"strings"
	"testing"
	"time"
)

func TestForwardedInputAndToken(t *testing.T) {
	token, err := GenerateAliasToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 55 || HashAliasToken(token) != HashAliasToken(strings.ToUpper(token)) {
		t.Fatal("invalid token format or case handling")
	}
	if _, err := Parse(Input{SourceType: SourceTypeForwarded, Content: "hello"}, time.Now()); err != nil {
		t.Fatalf("forwarded parse: %v", err)
	}
}
