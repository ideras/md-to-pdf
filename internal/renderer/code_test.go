package renderer

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// cellsOf builds cells for a string where every rune occupies one column.
func cellsOf(s string) []codeCell {
	var cells []codeCell
	for _, r := range s {
		cells = append(cells, codeCell{r: r, tt: chroma.Text, cols: 1})
	}
	return cells
}

func joinCells(cells []codeCell) string {
	var b strings.Builder
	for _, c := range cells {
		b.WriteRune(c.r)
	}
	return b.String()
}

func joinLines(lines [][]codeCell) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = joinCells(l)
	}
	return out
}

func TestExpandTabs_UsesTabStops(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\tx", "    x"},
		{"a\tb", "a   b"},
		{"ab\tc", "ab  c"},
		{"abc\td", "abc d"},
		{"abcd\te", "abcd    e"},
		{"\t\tx", "        x"},
		{"a\t\tb", "a       b"},
		{"no tabs", "no tabs"},
		{"\t", "    "},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, joinCells(expandTabs(cellsOf(tc.in), 4)), "input %q", tc.in)
	}
}

func TestExpandTabs_ZeroWidthMarksDoNotAdvanceTheColumn(t *testing.T) {
	cells := []codeCell{
		{r: 'e', tt: chroma.Text, cols: 1},
		{r: 0x301, tt: chroma.Text, cols: 0}, // combining acute
		{r: '\t', tt: chroma.Text, cols: 1},
		{r: 'x', tt: chroma.Text, cols: 1},
	}
	require.Equal(t, "é   x", joinCells(expandTabs(cells, 4)))
}

func TestWrapCodeLine_IsLosslessAndWithinWidth(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	alphabet := []rune("ab  cde\tf_()0123456789 ")
	for iter := 0; iter < 400; iter++ {
		n := rng.Intn(120)
		src := make([]rune, n)
		for i := range src {
			src[i] = alphabet[rng.Intn(len(alphabet))]
		}
		maxCols := 1 + rng.Intn(30)
		line := expandTabs(cellsOf(string(src)), 4)
		wrapped := wrapCodeLine(line, maxCols)

		var rebuilt []codeCell
		for _, vis := range wrapped {
			require.LessOrEqual(t, cellCols(vis), maxCols, "line %q wider than %d", joinCells(vis), maxCols)
			rebuilt = append(rebuilt, vis...)
		}
		require.Equal(t, joinCells(line), joinCells(rebuilt), "wrapping lost, duplicated or reordered characters (maxCols=%d)", maxCols)
	}
}

func TestWrapCodeLine_BreaksAfterSpacesAndKeepsWhitespace(t *testing.T) {
	got := joinLines(wrapCodeLine(cellsOf("aaa bbb ccc"), 8))
	assert.Equal(t, []string{"aaa bbb ", "ccc"}, got, "break after the space run; the space stays on the first line")

	got = joinLines(wrapCodeLine(cellsOf("aaa    bbb"), 8))
	assert.Equal(t, []string{"aaa    ", "bbb"}, got, "a word that fits on its own line starts a new line; the spaces stay")

	got = joinLines(wrapCodeLine(cellsOf("aa bbbbbbbbbbbb"), 8))
	assert.Equal(t, []string{"aa bbbbb", "bbbbbbb"}, got, "a word longer than a line is cut at the limit instead of leaving a short line")

	got = joinLines(wrapCodeLine(cellsOf("aaaa  bbbb"), 6))
	assert.Equal(t, []string{"aaaa  ", "bbbb"}, got)
}

func TestWrapCodeLine_HardCutsOverlongWordsAndKeepsEveryCharacter(t *testing.T) {
	word := strings.Repeat("0123456789", 5) + "END"
	got := joinLines(wrapCodeLine(cellsOf(word), 20))
	require.Equal(t, 3, len(got))
	assert.Equal(t, word, strings.Join(got, ""))
	assert.True(t, strings.HasSuffix(got[len(got)-1], "END"))
}

func TestWrapCodeLine_DoesNotLeaveIndentationOnlyLines(t *testing.T) {
	line := "        " + strings.Repeat("w", 12) // indent of 8 then a 12-wide word, limit 16
	got := joinLines(wrapCodeLine(cellsOf(line), 16))
	assert.Equal(t, []string{"        wwwwwwww", "wwww"}, got)
}

func TestWrapCodeLine_EmptyAndSingleLine(t *testing.T) {
	assert.Equal(t, [][]codeCell{nil}, wrapCodeLine(nil, 10))
	assert.Equal(t, []string{"short"}, joinLines(wrapCodeLine(cellsOf("short"), 10)))
}

func TestWrapCodeLine_KeepsCombiningMarkWithItsBase(t *testing.T) {
	cells := []codeCell{
		{r: 'a', cols: 1}, {r: 'b', cols: 1},
		{r: 'e', cols: 1}, {r: 0x301, cols: 0},
		{r: 'c', cols: 1},
	}
	for _, vis := range wrapCodeLine(cells, 3) {
		require.NotEmpty(t, vis)
		assert.NotEqual(t, 0, vis[0].cols, "a visual line must not start with a combining mark")
	}
}

func TestLayoutCode_MarksContinuationLinesOnly(t *testing.T) {
	lines := [][]codeCell{cellsOf(strings.Repeat("x", 25)), nil, cellsOf("short")}
	visual := layoutCode(lines, 10, 4)
	require.Len(t, visual, 5)
	assert.Equal(t, []bool{false, true, true, false, false},
		[]bool{visual[0].continuation, visual[1].continuation, visual[2].continuation, visual[3].continuation, visual[4].continuation})
	assert.Equal(t, []int{0, 0, 0, 1, 2}, []int{visual[0].logical, visual[1].logical, visual[2].logical, visual[3].logical, visual[4].logical})
	assert.Empty(t, visual[3].cells, "a blank line in the source is an empty, non-continuation line")
}

func TestBuildCodeLines_PreservesWhitespaceBlankLinesAndOrder(t *testing.T) {
	lines, stats := buildCodeLines([]styledRun{{text: "  a  b\n\n\t \nlast\n", tt: chroma.Text}})
	assert.False(t, stats.any())
	assert.Equal(t, []string{"  a  b", "", "\t ", "last", ""}, joinLines(lines))
}

func TestBuildCodeLines_UnicodeIsReportedNotSilentlyChanged(t *testing.T) {
	// Accented Spanish text and BMP symbols the font has must pass through.
	lines, stats := buildCodeLines([]styledRun{{text: "// años: señal → ok é", tt: chroma.Comment}})
	assert.False(t, stats.any())
	assert.Equal(t, "// años: señal → ok é", joinCells(lines[0]))

	// A supplementary-plane character, a CJK character the font lacks, a ZWJ and a
	// variation selector are reported; none is silently dropped without a count.
	src := "a\U0001F680b中c‍d️e"
	lines, stats = buildCodeLines([]styledRun{{text: src, tt: chroma.Text}})
	require.True(t, stats.any())
	assert.Equal(t, 2, stats.replaced, "rocket and CJK are replaced by a visible U+FFFD")
	assert.Equal(t, 2, stats.omitted, "ZWJ and VS16 are invisible and omitted")
	assert.Equal(t, "a�b�cde", joinCells(lines[0]))
	assert.Equal(t, 0, stats.firstLine)
	assert.Contains(t, stats.summary(), "U+1F680")
	assert.NotContains(t, stats.summary(), "a�b", "the summary must never quote the code")
}

func TestBuildCodeLines_InvalidUTF8IsCounted(t *testing.T) {
	lines, stats := buildCodeLines([]styledRun{{text: "ok\xff\xfeend", tt: chroma.Text}})
	assert.Equal(t, 2, stats.invalid)
	assert.Equal(t, "ok��end", joinCells(lines[0]))
}

func TestBuildCodeLines_ReportsTheFirstAffectedLine(t *testing.T) {
	_, stats := buildCodeLines([]styledRun{{text: "fine\nalso fine\nbad \U0001F600\nworse \U0001F600\n", tt: chroma.Text}})
	assert.Equal(t, 2, stats.firstLine)
	assert.Equal(t, 2, stats.replaced)
	assert.Equal(t, []rune{0x1F600}, stats.codepoint, "distinct code points are listed once")
}

func TestBuildCodeLines_CombiningMarkHasZeroColumns(t *testing.T) {
	lines, stats := buildCodeLines([]styledRun{{text: "é", tt: chroma.Text}})
	require.False(t, stats.any())
	require.Len(t, lines[0], 2)
	assert.Equal(t, 1, lines[0][0].cols)
	assert.Equal(t, 0, lines[0][1].cols)
}

func TestHighlightRuns_ReproducesSourceOrFallsBack(t *testing.T) {
	sources := []string{
		"int main() {\n\treturn 0;\n}",
		"int main() {\n\treturn 0;\n}\n",
		"\n\n  leading blank lines   \n\n",
		"Token Lexer::nextToken() {\n    // The actual work.\n}\n\n",
		"x = 1\r\n", // carriage returns are normalised before highlighting
	}
	for _, src := range sources {
		src = normalizeCodeNewlines(src)
		runs, ok := highlightRuns("c++", src)
		if !ok {
			continue // falling back to plain text is always acceptable
		}
		var b strings.Builder
		for _, run := range runs {
			b.WriteString(run.text)
		}
		assert.Equal(t, src, b.String(), "highlighting must not change the source")
	}

	runs, ok := highlightRuns("c++", "int main() {}")
	require.True(t, ok)
	assert.Greater(t, len(runs), 1, "recognised languages keep their token styles")
}

func TestHighlightRuns_UnknownAndEmptyLanguagesFallBack(t *testing.T) {
	for _, lang := range []string{"", "no-such-language-xyz", "weirdlang"} {
		_, ok := highlightRuns(lang, "some text")
		assert.False(t, ok, "language %q", lang)
	}
}

func TestNormalizeCodeNewlines(t *testing.T) {
	assert.Equal(t, "a\nb\nc\n", normalizeCodeNewlines("a\r\nb\rc\n"))
	assert.Equal(t, "a\n\nb", normalizeCodeNewlines("a\r\n\r\nb"))
}

// --- end-to-end renderer behaviour -------------------------------------------

type renderResult struct {
	lines    []placedCodeLine
	warnings []Warning
	headings []placedHeading
	pdf      []byte
}

func renderTraced(t *testing.T, md string, opts Options) renderResult {
	t.Helper()
	var res renderResult
	opts.codeTrace = func(l placedCodeLine) { res.lines = append(res.lines, l) }
	opts.headingTrace = func(h placedHeading) { res.headings = append(res.headings, h) }
	opts.Warn = func(w Warning) { res.warnings = append(res.warnings, w) }
	var out bytes.Buffer
	require.NoError(t, Render([]byte(md), &out, opts))
	require.True(t, bytes.HasPrefix(out.Bytes(), []byte("%PDF-")))
	res.pdf = out.Bytes()
	return res
}

// assertWithinPage fails if any drawn code line leaves the printable area,
// collides with the reserved footer band, or is cut off.
func assertWithinPage(t *testing.T, lines []placedCodeLine, topLimit float64) {
	t.Helper()
	const pageW, pageH = 210.0, 297.0
	for _, l := range lines {
		require.GreaterOrEqual(t, l.X, marginLeft, "line starts left of the margin")
		require.LessOrEqual(t, l.X+l.W, pageW-marginRight+1e-6, "line %q runs past the right margin", l.Text)
		require.GreaterOrEqual(t, l.Y, topLimit-1e-6, "line drawn over the header area")
		require.LessOrEqual(t, l.Y+l.H, pageH-marginBottom+1e-6, "line drawn into the footer band")
	}
}

func TestRenderCode_PaintsBackgroundForEveryWrappedLine(t *testing.T) {
	r := newTableTestRenderer(t)
	r.pdf.SetCompression(false)

	command := "go run ./cmd/md2pdf --font-config examples/fonts.local.toml examples/custom-fonts.md /tmp/custom-fonts.pdf"
	yBefore := r.pdf.GetY()
	var traced []placedCodeLine
	r.codeTrace = func(l placedCodeLine) { traced = append(traced, l) }
	r.renderCode("", command, codeBlockInfo{index: 1})
	require.Len(t, traced, 2, "the reported command should wrap onto two visual lines")
	assert.Equal(t, command, traced[0].Text+traced[1].Text)
	assert.False(t, traced[0].Continuation)
	assert.True(t, traced[1].Continuation)
	assert.InDelta(t, 2*lineHeight+8, r.pdf.GetY()-yBefore, 0.01, "two lines plus the spacing around the block")

	var output bytes.Buffer
	require.NoError(t, r.pdf.Output(&output))
	require.Equal(t, 2, bytes.Count(output.Bytes(), []byte(" re f\n")),
		"each wrapped visual line must have a filled background rectangle")
}

func TestRenderCode_WrapsEveryCodePathWithinTheBox(t *testing.T) {
	longRegex := strings.Repeat("x", 60) + "(" + strings.Repeat("ab|", 40) + ")MIDDLE" + strings.Repeat("y", 90) + "THE_END"
	longCpp := `std::string s = "` + strings.Repeat("long_string_", 20) + `"; // ` + strings.Repeat("comment ", 20) + "LAST"
	cases := []struct{ name, md, last string }{
		{"text fence", "```text\n" + longRegex + "\n```\n", "THE_END"},
		{"highlighted c++", "```c++ title=\"2a.code\"\n" + longCpp + "\n```\n", "LAST"},
		{"unknown language", "```nosuchlang\n" + longRegex + "\n```\n", "THE_END"},
		{"no language", "```\n" + longRegex + "\n```\n", "THE_END"},
		{"indented code", "    " + longRegex + "\n", "THE_END"},
		{"longer fence", "````text\n```\n" + longRegex + "\n```\n````\n", "THE_END"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := renderTraced(t, tc.md, Options{})
			require.NotEmpty(t, res.lines)
			assertWithinPage(t, res.lines, marginTop)

			var joined strings.Builder
			for _, l := range res.lines {
				joined.WriteString(l.Text)
			}
			assert.Contains(t, joined.String(), tc.last, "the final characters must be drawn")
			if strings.Contains(tc.md, longRegex) {
				assert.Contains(t, joined.String(), longRegex, "beginning, middle and end survive in order")
			}
			if tc.name == "longer fence" {
				assert.Contains(t, res.lines[0].Text, "```", "backtick fence lines inside a longer fence are literal code")
			}
			continuations := 0
			for _, l := range res.lines {
				if l.Continuation {
					continuations++
				}
			}
			assert.Positive(t, continuations, "the overlong line must be wrapped and its continuation marked")
		})
	}
}

func TestRenderCode_KeepsSyntaxHighlightingColours(t *testing.T) {
	render := func(lang string) string {
		r := newTableTestRenderer(t)
		r.pdf.SetCompression(false)
		r.renderCode(lang, "int main() { return 42; } // note", codeBlockInfo{index: 1})
		var out bytes.Buffer
		require.NoError(t, r.pdf.Output(&out))
		return out.String()
	}
	highlighted := render("c++")
	assert.Contains(t, highlighted, "0.000 0.467 0.667 rg", "keywords stay blue")
	assert.Contains(t, highlighted, "0.600 0.000 0.600 rg", "numbers stay magenta")
	assert.Contains(t, highlighted, "0.600 0.600 0.533 rg", "comments stay grey-green")

	for _, lang := range []string{"", "nosuchlang"} {
		plain := render(lang)
		assert.NotContains(t, plain, "0.000 0.467 0.667 rg", "language %q falls back to uncoloured text", lang)
	}
}

func TestRenderCode_TabsRenderWithoutExtraLineBreaks(t *testing.T) {
	res := renderTraced(t, "```c++\nint main() {\n\tint x;\n\t\tint y;\n  \tz;\n}\n```\n", Options{})
	var texts []string
	for _, l := range res.lines {
		texts = append(texts, l.Text)
		assert.False(t, l.Continuation, "a tab must not force a visual line break")
	}
	assert.Equal(t, []string{"int main() {", "    int x;", "        int y;", "    z;", "}"}, texts)
}

func TestRenderCode_KeepsBlankLinesAtBothEnds(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want []string
	}{
		{"single line", "```text\nabc\n```\n", []string{"abc"}},
		{"trailing newline kept as blank line", "```text\nabc\n\n```\n", []string{"abc", ""}},
		{"two blank lines kept", "```text\nabc\n\n\n```\n", []string{"abc", "", ""}},
		{"leading blank line kept", "```text\n\nabc\n```\n", []string{"", "abc"}},
		{"blank block draws nothing", "```text\n\n```\n", nil},
		{"whitespace-only block stays a line", "```text\n   \n```\n", []string{"   "}},
		{"indented code", "    abc\n\n    def\n\n\ntext\n", []string{"abc", "", "def"}},
		{"crlf input", "```text\r\nabc\r\n\r\n```\r\n", []string{"abc", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := renderTraced(t, tc.md, Options{})
			var got []string
			for _, l := range res.lines {
				got = append(got, l.Text)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRenderCode_LongBlockPaginatesWithEveryLineExactlyOnce(t *testing.T) {
	var src strings.Builder
	src.WriteString("# Title\n\n```c++ title=\"2a.code\"\n")
	const total = 260
	for i := 0; i < total; i++ {
		fmt.Fprintf(&src, "    line_%04d(); // sentinel\n", i)
	}
	src.WriteString("```\n")

	for _, header := range []Header{{}, {Title: "Header Title"}} {
		res := renderTraced(t, src.String(), Options{PageNumbers: true, Header: header})
		top := marginTop
		if header.Title != "" {
			top = marginTop + 12 + 4 // header divider plus gap
		}
		assertWithinPage(t, res.lines, top)

		seen := map[string]int{}
		lastPage := 0
		for _, l := range res.lines {
			require.GreaterOrEqual(t, l.Page, lastPage, "pages must not go backwards")
			lastPage = l.Page
			seen[strings.TrimSpace(strings.Split(l.Text, "(")[0])]++
		}
		for i := 0; i < total; i++ {
			require.Equal(t, 1, seen[fmt.Sprintf("line_%04d", i)], "line %d must appear exactly once", i)
		}
		assert.Greater(t, lastPage, 2, "the block should span several pages")
	}
}

func TestRender_PageNumbersAreOptional(t *testing.T) {
	md := "# T\n\ntext\n"
	with := renderTraced(t, md, Options{PageNumbers: true})
	without := renderTraced(t, md, Options{})
	assert.Greater(t, len(with.pdf), len(without.pdf))
}

// headingNearPageEnd renders section after a growing number of one-line
// paragraphs, so that its heading visits every position near the page bottom.
func headingNearPageEnd(t *testing.T, section string, check func(filler int, heading placedHeading, res renderResult)) {
	t.Helper()
	for filler := 5; filler < 40; filler++ {
		src := strings.Repeat("Filler paragraph.\n\n", filler) + section
		res := renderTraced(t, src, Options{})
		require.NotEmpty(t, res.headings)
		check(filler, res.headings[0], res)
	}
}

func TestRender_KeepsHeadingWithTheStartOfItsCode(t *testing.T) {
	code := "```go\n" + strings.Repeat("line()\n", 12) + "```\n"
	for name, section := range map[string]string{
		"directly after the heading": "### Example\n\n" + code,
		"after a short introduction": "### Example\n\n**Input:** `a`  \n**Output:** `b`  \n**State:** `c`\n\n" + code,
		"after nested headings":      "## Examples\n\n### First\n\nRun this:\n\n" + code,
	} {
		t.Run(name, func(t *testing.T) {
			headingNearPageEnd(t, section, func(filler int, heading placedHeading, res renderResult) {
				require.Equal(t, heading.Page, res.lines[0].Page,
					"with %d filler paragraphs the heading (y=%.1f) is separated from its first code line", filler, heading.Y)
			})
		})
	}
}

func TestRender_HeadingBeforeProseDoesNotLeaveALargeGap(t *testing.T) {
	// Only the first lines of ordinary text are kept with a heading, however many
	// paragraphs follow it.
	section := "### Topic\n\n" + strings.Repeat("A paragraph of the section.\n\n", 12)
	lowest := 0.0
	headingNearPageEnd(t, section, func(_ int, heading placedHeading, _ renderResult) {
		if heading.Page == 1 {
			lowest = math.Max(lowest, heading.Y)
		}
	})
	assert.Greater(t, lowest, 297-marginBottom-6*lineHeight, "a heading may be placed until a few lines before the page end")
	assert.Less(t, lowest, 297-marginBottom-2*lineHeight, "but not so low that it is left alone")
}

func TestRender_WarnsAboutUnsupportedCharactersWithoutQuotingThem(t *testing.T) {
	md := "```c++ title=\"2c.code\"\nint a;\n// \U0001F680 secret_text\nint b;\n```\n"
	res := renderTraced(t, md, Options{SourceLineOffset: 10})
	require.Len(t, res.warnings, 1)
	w := res.warnings[0]
	assert.Equal(t, WarningUnsupportedCharacters, w.Code)
	assert.Equal(t, `code block 1 ("2c.code"), line 13`, w.Location, "offset 10 + the second content line (line 3 of the body)")
	assert.Contains(t, w.Message, "U+1F680")
	assert.NotContains(t, w.Message+w.Location, "secret_text")
	require.Len(t, res.lines, 3)
	assert.Contains(t, res.lines[1].Text, "�", "the replacement is visible, not silent")
}

func TestRender_NormalProseKeepsEmojiAndDoesNotWarn(t *testing.T) {
	res := renderTraced(t, "Hello 👍 world ✅\n\n| a | b |\n|---|---|\n| 😀 | ok |\n", Options{})
	assert.Empty(t, res.warnings)
}

// --- Markdown text decoding -----------------------------------------------------

func TestDecodeMarkdownText(t *testing.T) {
	cases := []struct{ in, want string }{
		{`Prueba I \(Análisis Léxico\)`, "Prueba I (Análisis Léxico)"},
		{`a\. Literales`, "a. Literales"},
		{`star \* and \\ backslash and \_ and \# and \[x\]`, `star * and \ backslash and _ and # and [x]`},
		{`not an escape: \a \é \1`, `not an escape: \a \é \1`},
		{`Tom &amp; Jerry &lt;3 &copy; &nbsp;|`, "Tom & Jerry <3 ©  |"},
		{`&#65;&#x42;&#X43; &#0; &#xD800;`, "ABC � �"},
		{`\&amp; stays literal`, `&amp; stays literal`},
		{`&notanentity; & alone &#; &#x;`, `&notanentity; & alone &#; &#x;`},
		{"nul\x00byte", "nul�byte"},
		{`trailing backslash \`, `trailing backslash \`},
		{"plain acentuación ñ", "plain acentuación ñ"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, decodeMarkdownText([]byte(tc.in)), "input %q", tc.in)
	}
}

// collectText returns the displayed text of every non-raw text node in md.
func collectText(t *testing.T, md string) []string {
	t.Helper()
	src := []byte(md)
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	r := &renderer{src: src}
	var out []string
	require.NoError(t, ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node := n.(type) {
		case *ast.Text:
			if entering {
				out = append(out, r.textOf(node))
			}
		case *ast.CodeSpan, *ast.FencedCodeBlock, *ast.CodeBlock:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	}))
	return out
}

func TestTextOf_HeadingsAndProseUnescapeButCodeStaysLiteral(t *testing.T) {
	got := collectText(t, "# Prueba I \\(Análisis Léxico\\)\n\n### a\\. Literales\n\nUse `a\\.b` and \\*stars\\*.\n\n```text\n0\\.[01]+\\\\n\n```\n")
	assert.Equal(t, []string{"Prueba I (Análisis Léxico)", "a. Literales", "Use ", " and *stars*."}, got)

	res := renderTraced(t, "```text\n\\(\\.\\*\\)\\\\d&amp;\n```\n", Options{})
	require.Len(t, res.lines, 1)
	assert.Equal(t, `\(\.\*\)\\d&amp;`, res.lines[0].Text, "backslashes and entities in code are never interpreted")
}
