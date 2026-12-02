package validate

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxErrorTextLength caps free-form error strings reported by printers.
const MaxErrorTextLength = 250

var ErrInvalidCharacters = errors.New("text contains control characters")

// RequiredString trims s and checks it's non-empty, has no control chars, and fits maxLen runes.
func RequiredString(s string, maxLen int, errEmpty, errTooLong error, allowNewlines bool) (string, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", errEmpty
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool {
		return unicode.IsControl(r) && !(allowNewlines && (r == '\n' || r == '\r'))
	}) {
		return "", ErrInvalidCharacters
	}
	if utf8.RuneCountInString(trimmed) > maxLen {
		return "", errTooLong
	}
	return trimmed, nil
}

// OptionalString is RequiredString for PATCH-style fields; nil means "not provided".
func OptionalString(s *string, maxLen int, errEmpty, errTooLong error, allowNewlines bool) (*string, error) {
	if s == nil {
		return nil, nil
	}
	v, err := RequiredString(*s, maxLen, errEmpty, errTooLong, allowNewlines)
	if err != nil {
		return nil, err
	}
	return &v, nil
}


// ErrorText drops control characters (keeping \n and \t), trims, and truncates to maxLen runes, adding "…" when cut.
func ErrorText(s string, maxLen int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	runes := []rune(s) // cut on rune boundaries, never mid-UTF-8 sequence
	return strings.TrimSpace(string(runes[:maxLen-1])) + "…"
}