package validation

import (
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	for _, tc := range []struct {
		value string
		bad   bool
	}{{"a\x00b", true}, {"\x7f", true}, {"\u0085", true}, {strings.Repeat("é", 4), false}, {strings.Repeat("é", 5), true}, {"a\nb", true}} {
		if err := Text("field", tc.value, 4); (err != nil) != tc.bad {
			t.Errorf("Text(%q) = %v", tc.value, err)
		}
	}
}
func TestNote(t *testing.T) {
	for _, tc := range []struct {
		value string
		bad   bool
	}{{"a\x00b", true}, {"\x7f", true}, {"\u0085", true}, {strings.Repeat("é", 4), false}, {strings.Repeat("é", 5), true}, {"\n\t\r", false}} {
		if err := Note("field", tc.value, 4); (err != nil) != tc.bad {
			t.Errorf("Note(%q) = %v", tc.value, err)
		}
	}
}
