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

func TestAcceptsLegitimateText(t *testing.T) {
	for _, value := range []string{"Zoë", "Δημήτρης", "山田", "é", "🍕", "👩‍🍳", "🍕🍕🍕🍕"} {
		if err := Text("field", value, 8); err != nil {
			t.Errorf("Text(%q) = %v", value, err)
		}
		if err := Note("field", value, 8); err != nil {
			t.Errorf("Note(%q) = %v", value, err)
		}
	}
	if err := Text("field", "🍕🍕🍕🍕", 4); err != nil {
		t.Errorf("Text at limit = %v", err)
	}
	if err := Text("field", "🍕🍕🍕🍕🍕", 4); err == nil {
		t.Error("Text over limit accepted")
	}
}

func TestTextRejectsTab(t *testing.T) {
	if err := Text("field", "a\tb", 8); err == nil {
		t.Error("Text accepted a tab")
	}
	if err := Note("field", "a\tb", 8); err != nil {
		t.Errorf("Note rejected a tab: %v", err)
	}
}
