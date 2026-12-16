package renderer

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/util"
)

// decodeMarkdownText converts the raw source of a Markdown text node into the
// characters a reader should see: backslash escapes of ASCII punctuation are
// removed, numeric and named character references are resolved, and NUL becomes
// U+FFFD. It mirrors goldmark's own HTML text writer (minus HTML escaping) so
// "\(" displays as "(" and "&amp;" as "&". Code spans and code blocks never go
// through this function: their content is literal.
func decodeMarkdownText(src []byte) string {
	if !bytes.ContainsAny(src, "\\&\x00") {
		return string(src)
	}
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		switch c := src[i]; {
		case c == '\\' && i+1 < len(src) && util.IsPunct(src[i+1]):
			b.WriteByte(src[i+1])
			i += 2
		case c == 0:
			b.WriteRune('\uFFFD')
			i++
		case c == '&':
			if n, decoded := decodeReference(src[i:]); n > 0 {
				b.WriteString(decoded)
				i += n
			} else {
				b.WriteByte(c)
				i++
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// decodeReference decodes a character reference at the start of s (which begins
// with '&'). It returns the number of bytes consumed, or 0 when s does not start
// with a valid reference.
func decodeReference(s []byte) (consumed int, decoded string) {
	if len(s) < 3 {
		return 0, ""
	}
	if s[1] == '#' {
		start, base, valid := 2, 10, util.IsNumeric
		if s[2] == 'x' || s[2] == 'X' {
			start, base, valid = 3, 16, util.IsHexDecimal
		}
		end := start
		for end < len(s) && valid(s[end]) {
			end++
		}
		digits := end - start
		maxDigits := 7
		if base == 16 {
			maxDigits = 6
		}
		if digits == 0 || digits > maxDigits || end >= len(s) || s[end] != ';' {
			return 0, ""
		}
		v, err := strconv.ParseUint(string(s[start:end]), base, 32)
		if err != nil {
			return 0, ""
		}
		return end + 1, string(util.ToValidRune(rune(v)))
	}

	end := 1
	for end < len(s) && util.IsAlphaNumeric(s[end]) {
		end++
	}
	if end == 1 || end >= len(s) || s[end] != ';' {
		return 0, ""
	}
	entity, ok := util.LookUpHTML5EntityByName(string(s[1:end]))
	if !ok {
		return 0, ""
	}
	return end + 1, string(entity.Characters)
}
