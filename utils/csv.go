package utils

import "regexp"

var plainNumber = regexp.MustCompile(`^[+-]?[0-9][0-9 ().-]*$`)

// SafeCell stops a spreadsheet from running text that a visitor typed as a
// formula. Phone numbers and other plain numbers stay as they are.
func SafeCell(s string) string {
	if s == "" || plainNumber.MatchString(s) {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}
