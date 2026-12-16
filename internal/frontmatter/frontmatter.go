// Package frontmatter recognises and removes the YAML block that may head a
// Markdown document. It accepts any YAML mapping and attaches no meaning to its
// keys.
package frontmatter

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

// maxBytes bounds the YAML that is handed to the parser.
const maxBytes = 64 << 10

// ErrInvalid is wrapped by every error returned from Strip.
var ErrInvalid = errors.New("front matter")

// Reason classifies why a leading "---" line could not be read as front matter.
type Reason string

// Rejection reasons.
const (
	ReasonUnterminated Reason = "no closing --- line"
	ReasonTooLarge     Reason = "block is too large"
	ReasonMalformed    Reason = "not valid YAML"
	ReasonNotMapping   Reason = "not a list of \"key: value\" pairs"
)

// Error describes a rejected block. It never repeats the block's content, which
// is metadata the caller asked to keep out of sight.
type Error struct {
	Reason Reason
	// Line is the 1-based document line of a YAML syntax problem, or 0.
	Line int
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("%v: the document starts with --- but the block is not front matter: %s", ErrInvalid, e.Reason)
	if e.Line > 0 {
		msg += fmt.Sprintf(" (line %d)", e.Line)
	}
	return msg
}

// Unwrap lets callers match errors.Is(err, ErrInvalid).
func (e *Error) Unwrap() error { return ErrInvalid }

var yamlLineRE = regexp.MustCompile(`line (\d+)`)

// Strip removes the YAML front matter at the very start of src. body is an
// unmodified suffix of src and removedLines is the number of source lines before
// it, so line n of body is line removedLines+n of the original document.
//
// A document whose first line is not "---" has no front matter and is returned
// as it is, with removedLines 0. A leading "---" can also be an ordinary thematic
// break, so a block that is not closed or is not a YAML mapping is an error:
// removing it could delete text, and keeping it could reveal metadata.
func Strip(src []byte) (body []byte, removedLines int, err error) {
	data := bytes.TrimPrefix(src, []byte("\xEF\xBB\xBF"))

	first, rest := cutLine(data)
	if !isDelimiter(first) {
		return src, 0, nil
	}

	start := len(data) - len(rest)
	for lines := 2; len(rest) > 0; lines++ {
		line, next := cutLine(rest)
		end := len(data) - len(rest)
		if isDelimiter(line) || isDocumentEnd(line) {
			if err := checkMapping(data[start:end]); err != nil {
				return nil, 0, err
			}
			return next, lines, nil
		}
		if end-start > maxBytes {
			return nil, 0, &Error{Reason: ReasonTooLarge}
		}
		rest = next
	}
	return nil, 0, &Error{Reason: ReasonUnterminated}
}

// checkMapping reports an error unless block is a YAML mapping or empty. Only
// the syntax tree is inspected; values are never interpreted.
func checkMapping(block []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(block, &doc); err != nil {
		// yaml errors may quote values, so only the line number is surfaced.
		line := 0
		if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
			if n, convErr := strconv.Atoi(m[1]); convErr == nil {
				line = n + 1 // the block starts on document line 2
			}
		}
		return &Error{Reason: ReasonMalformed, Line: line}
	}
	if len(doc.Content) > 0 && doc.Content[0].Kind != yaml.MappingNode {
		return &Error{Reason: ReasonNotMapping}
	}
	return nil
}

// cutLine splits off the first line, without its terminator.
func cutLine(data []byte) (line, rest []byte) {
	line, rest, _ = bytes.Cut(data, []byte("\n"))
	return line, rest
}

// isDelimiter reports whether line is a "---" front matter fence.
func isDelimiter(line []byte) bool {
	return bytes.Equal(bytes.TrimRight(line, " \t\r"), []byte("---"))
}

// isDocumentEnd reports whether line is the YAML document-end marker, which may
// close front matter in place of "---".
func isDocumentEnd(line []byte) bool {
	return bytes.Equal(bytes.TrimRight(line, " \t\r"), []byte("..."))
}
