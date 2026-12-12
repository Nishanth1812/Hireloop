package contacts

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeTrimsAndAcceptsOptionalFields(t *testing.T) {
	got, err := Normalize(Input{Name: "  Sam Rivera ", Title: " Recruiter ", Email: " sam@acme.test ", Link: " https://linkedin.com/in/sam ", Notes: " met at fair "})
	if err != nil {
		t.Fatal(err)
	}
	want := Input{Name: "Sam Rivera", Title: "Recruiter", Email: "sam@acme.test", Link: "https://linkedin.com/in/sam", Notes: "met at fair"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if _, err := Normalize(Input{Name: "Sam"}); err != nil {
		t.Fatalf("name alone must be valid: %v", err)
	}
}

func TestNormalizeRejectsBadValues(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	cases := map[string]Input{
		"empty name":        {Name: "   "},
		"long name":         {Name: long(MaxName + 1)},
		"long title":        {Name: "S", Title: long(MaxTitle + 1)},
		"long notes":        {Name: "S", Notes: long(MaxNotes + 1)},
		"display-name mail": {Name: "S", Email: "Sam <sam@acme.test>"},
		"mail list":         {Name: "S", Email: "a@b.test, c@d.test"},
		"not an email":      {Name: "S", Email: "sam"},
		"javascript link":   {Name: "S", Link: "javascript:alert(1)"},
		"no host link":      {Name: "S", Link: "https:///path"},
		"credentials link":  {Name: "S", Link: "https://user:pw@example.test/"},
		"relative link":     {Name: "S", Link: "/in/sam"},
	}
	for name, in := range cases {
		if _, err := Normalize(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestPatchEmpty(t *testing.T) {
	if !(Patch{}).Empty() {
		t.Fatal("zero patch must be empty")
	}
	name := "x"
	if (Patch{Name: &name}).Empty() {
		t.Fatal("patch with a field must not be empty")
	}
}
