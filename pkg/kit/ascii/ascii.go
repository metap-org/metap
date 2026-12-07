// Package ascii classifies the ASCII characters that identifiers, host names and keys are made of.
package ascii

// IsLower reports whether c is a to z.
func IsLower(c rune) bool { return c >= 'a' && c <= 'z' }

// IsUpper reports whether c is A to Z.
func IsUpper(c rune) bool { return c >= 'A' && c <= 'Z' }

// IsDigit reports whether c is 0 to 9.
func IsDigit(c rune) bool { return c >= '0' && c <= '9' }

// IsLetter reports whether c is an ASCII letter.
func IsLetter(c rune) bool { return IsLower(c) || IsUpper(c) }

// IsAlnum reports whether c is an ASCII letter or digit.
func IsAlnum(c rune) bool { return IsLetter(c) || IsDigit(c) }

// IsHexDigit reports whether c is a hexadecimal digit of either case.
func IsHexDigit(c rune) bool {
	lower := c | 0x20 // folds A-F onto a-f
	return IsDigit(c) || (lower >= 'a' && lower <= 'f')
}
