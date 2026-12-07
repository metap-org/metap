// Tokenizer for the JQL grammar — turns a query string into a flat slice of tokens, validated
// only at the lexical level (quoting, number syntax); field names and operator/type
// compatibility are checked later, by the codegen stage.
package query

import (
	"fmt"
	"strings"
)

// InvalidJqlError is a malformed or disallowed JQL query — a clean 400-shaped error, never a
// panic or a raw internal error.
type InvalidJqlError struct{ Message string }

func (e *InvalidJqlError) Error() string { return e.Message }

func jqlErr[T any](format string, args ...any) (T, error) {
	var zero T
	return zero, &InvalidJqlError{Message: fmt.Sprintf(format, args...)}
}

type jqlTokenKind int

const (
	tokIdent jqlTokenKind = iota
	tokStr
	tokNumber
	tokLParen
	tokRParen
	tokComma
	tokEq
	tokNe
	tokGt
	tokGte
	tokLt
	tokLte
	tokTilde
	tokNotTilde
	tokKwAnd
	tokKwOr
	tokKwNot
	tokKwIn
	tokKwIs
	tokKwEmpty
	tokKwOrder
	tokKwBy
	tokKwAsc
	tokKwDesc
	tokKwTrue
	tokKwFalse
	tokEof
)

type jqlToken struct {
	kind jqlTokenKind
	text string // Ident/Str/Number payload
}

func jqlKeyword(word string) (jqlToken, bool) {
	switch strings.ToUpper(word) {
	case "AND":
		return jqlToken{kind: tokKwAnd}, true
	case "OR":
		return jqlToken{kind: tokKwOr}, true
	case "NOT":
		return jqlToken{kind: tokKwNot}, true
	case "IN":
		return jqlToken{kind: tokKwIn}, true
	case "IS":
		return jqlToken{kind: tokKwIs}, true
	case "EMPTY":
		return jqlToken{kind: tokKwEmpty}, true
	case "ORDER":
		return jqlToken{kind: tokKwOrder}, true
	case "BY":
		return jqlToken{kind: tokKwBy}, true
	case "ASC":
		return jqlToken{kind: tokKwAsc}, true
	case "DESC":
		return jqlToken{kind: tokKwDesc}, true
	case "TRUE":
		return jqlToken{kind: tokKwTrue}, true
	case "FALSE":
		return jqlToken{kind: tokKwFalse}, true
	default:
		return jqlToken{}, false
	}
}

// maxJqlLen is a generous ceiling against pathological/abusive input (e.g. thousands of
// "NOT NOT NOT ...") reaching the recursive-descent parser at all — same defensive posture as
// ListInput.Limit's cap.
const maxJqlLen = 2000

func jqlTokenize(input string) ([]jqlToken, error) {
	if len(input) > maxJqlLen {
		return jqlErr[[]jqlToken]("Query too long (max %d characters)", maxJqlLen)
	}
	runes := []rune(input)
	var tokens []jqlToken
	i := 0
	for i < len(runes) {
		if strings.ContainsRune(" \t\n\r", runes[i]) {
			i++
			continue
		}
		token, next, err := lexToken(runes, i)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
		i = next
	}
	tokens = append(tokens, jqlToken{kind: tokEof})
	return tokens, nil
}

// jqlSymbols are the one-character tokens, jqlWithEquals those that "=" turns into another one.
var (
	jqlSymbols = map[rune]jqlTokenKind{
		'(': tokLParen,
		')': tokRParen,
		',': tokComma,
		'=': tokEq,
		'~': tokTilde,
		'>': tokGt,
		'<': tokLt,
	}
	jqlWithEquals = map[rune]jqlTokenKind{
		'>': tokGte,
		'<': tokLte,
		'!': tokNe,
	}
)

// lexToken reads the token starting at i and returns where the next one may start.
func lexToken(runes []rune, i int) (jqlToken, int, error) {
	c := runes[i]
	var following rune
	if i+1 < len(runes) {
		following = runes[i+1]
	}
	if kind, ok := jqlWithEquals[c]; ok && following == '=' {
		return jqlToken{kind: kind}, i + 2, nil
	}
	if c == '!' {
		if following == '~' {
			return jqlToken{kind: tokNotTilde}, i + 2, nil
		}
		_, err := jqlErr[jqlToken]("Unexpected '!' (expected '!=' or '!~')")
		return jqlToken{}, i, err
	}
	if kind, ok := jqlSymbols[c]; ok {
		return jqlToken{kind: kind}, i + 1, nil
	}
	switch {
	case c == '\'' || c == '"':
		return lexString(runes, i)
	case isDigit(c) || (c == '-' && isDigit(following)):
		token, next := lexNumber(runes, i)
		return token, next, nil
	case isAlpha(c) || c == '_':
		token, next := lexWord(runes, i)
		return token, next, nil
	default:
		_, err := jqlErr[jqlToken]("Unexpected character '%c'", c)
		return jqlToken{}, i, err
	}
}

// lexString reads a quoted literal; a backslash takes the next character as it is.
func lexString(runes []rune, i int) (jqlToken, int, error) {
	quote := runes[i]
	var s strings.Builder
	for i++; i < len(runes); i++ {
		switch {
		case runes[i] == '\\' && i+1 < len(runes):
			i++
		case runes[i] == quote:
			return jqlToken{
				kind: tokStr,
				text: s.String(),
			}, i + 1, nil
		}
		s.WriteRune(runes[i])
	}
	_, err := jqlErr[jqlToken]("Unterminated string literal")
	return jqlToken{}, i, err
}

func lexNumber(runes []rune, i int) (jqlToken, int) {
	start := i
	i++
	for i < len(runes) && (isDigit(runes[i]) || runes[i] == '.') {
		i++
	}
	return jqlToken{
		kind: tokNumber,
		text: string(runes[start:i]),
	}, i
}

// lexWord reads a keyword or a field name.
func lexWord(runes []rune, i int) (jqlToken, int) {
	start := i
	for i < len(runes) && (isAlnum(runes[i]) || runes[i] == '_') {
		i++
	}
	word := string(runes[start:i])
	if kw, ok := jqlKeyword(word); ok {
		return kw, i
	}
	return jqlToken{
		kind: tokIdent,
		text: word,
	}, i
}

func isDigit(c rune) bool { return c >= '0' && c <= '9' }
func isAlpha(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isAlnum(c rune) bool { return isAlpha(c) || isDigit(c) }
