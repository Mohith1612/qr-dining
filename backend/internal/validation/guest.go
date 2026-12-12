package validation

import (
	"fmt"
	"unicode"
	"unicode/utf8"
)

const (
	MaxDisplayNameChars             = 50
	MaxDeviceFingerprintChars       = 128
	MaxNoteChars                    = 280
	MaxIdempotencyKeyChars          = 128
	MaxOrderItems                   = 50
	MaxModifiersPerLine             = 20
	MaxPublicBodyBytes        int64 = 64 << 10
)

func Text(field, value string, max int) error { return checkText(field, value, max, false) }
func Note(field, value string, max int) error { return checkText(field, value, max, true) }
func checkText(field, value string, max int, note bool) error {
	if utf8.RuneCountInString(value) > max {
		return fmt.Errorf("%s must be at most %d characters", field, max)
	}
	for _, r := range value {
		if note && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) {
			return fmt.Errorf("%s must not contain control characters", field)
		}
	}
	return nil
}
