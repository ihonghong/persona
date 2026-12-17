package codexstart

import (
	"cmp"
	"strings"
	"unicode"
)

// Slug is a folder name from a line of text, as the App names one: its ASCII
// words, lower case, joined by "-", whole words up to 40 characters; "chat"
// when it has none.
func Slug(title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r))
	})
	slug := ""
	for _, w := range words {
		next := w
		if slug != "" {
			next = slug + "-" + w
		}
		if len(next) > 40 {
			break
		}
		slug = next
	}
	return cmp.Or(slug, "chat")
}
