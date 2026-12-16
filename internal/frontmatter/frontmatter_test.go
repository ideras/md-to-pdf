package frontmatter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const block = "---\ntitle: My post\ntags: [a, b]\nnested:\n  key: SECRET\n---\n"

func TestStrip_RemovesAnyYAMLMappingAndKeepsTheBody(t *testing.T) {
	body := "\n# Heading\n\n---\n\nafter a thematic break\n\n---\nkey: value\n---\n"
	got, removed, err := Strip([]byte(block + body))
	require.NoError(t, err)
	assert.Equal(t, body, string(got), "the body is an unmodified suffix of the input")
	assert.Equal(t, 6, removed)
}

func TestStrip_AcceptedForms(t *testing.T) {
	cases := map[string]struct {
		src, body string
		removed   int
	}{
		"crlf":                      {"---\r\na: 1\r\n---\r\n# T\r\n", "# T\r\n", 3},
		"byte order mark":           {"\xEF\xBB\xBF---\na: 1\n---\n# T\n", "# T\n", 3},
		"document end marker":       {"---\na: 1\n...\n# T\n", "# T\n", 3},
		"spaces after the fences":   {"---  \na: 1\n---\t\n# T\n", "# T\n", 3},
		"empty block":               {"---\n---\n# T\n", "# T\n", 2},
		"only a comment":            {"---\n# nothing yet\n---\nbody\n", "body\n", 3},
		"nothing after the block":   {"---\na: 1\n---", "", 3},
		"repeated and numeric keys": {"---\na: 1\na: 2\n3: x\n---\nbody\n", "body\n", 5},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, removed, err := Strip([]byte(tc.src))
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(got))
			assert.Equal(t, tc.removed, removed)
		})
	}
}

func TestStrip_DocumentsWithoutFrontMatterAreReturnedAsTheyAre(t *testing.T) {
	for name, src := range map[string]string{
		"empty document":           "",
		"ordinary document":        "# T\n\ntext\n",
		"block after a blank line": "\n" + block,
		"block after a heading":    "# T\n\n" + block,
		"longer rule":              "----\na: 1\n----\n",
		"indented fence":           "  ---\na: 1\n---\n",
		"byte order mark":          "\xEF\xBB\xBF# T\n",
	} {
		t.Run(name, func(t *testing.T) {
			got, removed, err := Strip([]byte(src))
			require.NoError(t, err)
			assert.Equal(t, src, string(got))
			assert.Zero(t, removed)
		})
	}
}

func TestStrip_RejectsWhatIsNotFrontMatterWithoutEchoingIt(t *testing.T) {
	cases := map[string]struct {
		src    string
		reason Reason
		line   int
	}{
		"thematic break only":         {"---\n\nSECRET text\n", ReasonUnterminated, 0},
		"only the opening fence":      {"---", ReasonUnterminated, 0},
		"unterminated":                {"---\na: SECRET\n# T\n", ReasonUnterminated, 0},
		"text between thematic rules": {"---\n\nSECRET intro, not metadata.\n\n---\n\n# T\n", ReasonNotMapping, 0},
		"list":                        {"---\n- SECRET\n- b\n---\n", ReasonNotMapping, 0},
		"malformed":                   {"---\na: 1\nb: SECRET: oops\n---\n", ReasonMalformed, 3},
		"too large":                   {"---\n" + strings.Repeat("filler: SECRET\n", 20000) + "---\n", ReasonTooLarge, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body, removed, err := Strip([]byte(tc.src))
			require.ErrorIs(t, err, ErrInvalid)
			assert.Nil(t, body)
			assert.Zero(t, removed)
			var fmErr *Error
			require.ErrorAs(t, err, &fmErr)
			assert.Equal(t, tc.reason, fmErr.Reason)
			assert.Equal(t, tc.line, fmErr.Line)
			assert.NotContains(t, err.Error(), "SECRET")
		})
	}
}
