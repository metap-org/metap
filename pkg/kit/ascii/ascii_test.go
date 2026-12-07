package ascii

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEachClassHoldsExactlyItsCharacters(t *testing.T) {
	const (
		lower = "abcdefghijklmnopqrstuvwxyz"
		upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		digit = "0123456789"
	)
	for class, want := range map[string]struct {
		is      func(rune) bool
		members string
	}{
		"lower":  {IsLower, lower},
		"upper":  {IsUpper, upper},
		"digit":  {IsDigit, digit},
		"letter": {IsLetter, lower + upper},
		"alnum":  {IsAlnum, lower + upper + digit},
		"hex":    {IsHexDigit, digit + "abcdefABCDEF"},
	} {
		for c := rune(0); c < 300; c++ {
			assert.Equal(t, strings.ContainsRune(want.members, c), want.is(c), "%s %q", class, c)
		}
	}
}
