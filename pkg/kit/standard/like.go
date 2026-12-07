package standard

import "strings"

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// EscapeLike escapes LIKE's wildcards in text a user typed, so a search matches it literally.
func EscapeLike(s string) string { return likeEscaper.Replace(s) }
