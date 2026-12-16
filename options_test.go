package md2pdf_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	markdown "github.com/ideras/md-to-pdf"
)

// secret is a synthetic value that occurs only in front matter.
const secret = "FAKE-SECRET-001122"

const frontMatter = "---\ntitle: Synthetic notes\naccount: \"" + secret + "\"\ntags: [a, b]\n---\n"

// needPDFTools skips the calling test, with an explicit reason, when the
// poppler tools used for PDF-level assertions are missing.
func needPDFTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"pdftotext", "pdfinfo"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed: PDF-level text/geometry assertions were NOT run (Go-level tests still cover the layout)", tool)
		}
	}
}

func pdfText(t *testing.T, pdfPath string, args ...string) string {
	t.Helper()
	out, err := exec.Command("pdftotext", append(args, pdfPath, "-")...).CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func pdfPages(t *testing.T, pdfPath string) int {
	t.Helper()
	out, err := exec.Command("pdfinfo", pdfPath).CombinedOutput()
	require.NoError(t, err, string(out))
	m := regexp.MustCompile(`Pages:\s+(\d+)`).FindSubmatch(out)
	require.NotNil(t, m, string(out))
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

// convertDoc converts doc in a temporary directory and collects the warnings.
func convertDoc(t *testing.T, doc string, opts ...markdown.Option) (pdfPath string, warnings []markdown.Warning) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "doc.md"), filepath.Join(dir, "doc.pdf")
	writeFile(t, in, doc)
	opts = append(opts, markdown.WithWarningHandler(func(w markdown.Warning) { warnings = append(warnings, w) }))
	require.NoError(t, markdown.ConvertFile(in, out, opts...))
	return out, warnings
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// --- front matter -------------------------------------------------------------

func TestStripFrontMatter_LeavesTheBlockOutOfThePDF(t *testing.T) {
	needPDFTools(t)
	doc := frontMatter + "\n# Title\n\nAbove.\n\n---\n\nBelow.\n\n```yaml\n---\nkey: value\n---\n```\n"
	pdf, warnings := convertDoc(t, doc, markdown.WithStripFrontMatter())
	assert.Empty(t, warnings)

	text := pdfText(t, pdf, "-layout")
	for _, hidden := range []string{secret, "Synthetic notes", "account:"} {
		assert.NotContains(t, text, hidden)
	}
	for _, kept := range []string{"Title", "Above.", "Below.", "key: value"} {
		assert.Contains(t, text, kept, "only the block at the top is removed")
	}

	raw, err := os.ReadFile(pdf)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), secret, "nor may it reach the document properties")
	info, err := exec.Command("pdfinfo", pdf).CombinedOutput()
	require.NoError(t, err)
	assert.NotRegexp(t, `(?m)^(Title|Author|Subject|Keywords):`, string(info))
}

func TestStripFrontMatter_DocumentsWithoutFrontMatterConvertNormally(t *testing.T) {
	doc := []byte("# Title\n\ntext\n\n---\n\nmore\n")
	var plain, stripped bytes.Buffer
	require.NoError(t, markdown.Convert(doc, &plain))
	require.NoError(t, markdown.Convert(doc, &stripped, markdown.WithStripFrontMatter()))
	assert.Equal(t, plain.Len(), stripped.Len())
}

func TestStripFrontMatter_FailsWithoutOutputWhenTheBlockIsNotFrontMatter(t *testing.T) {
	for name, doc := range map[string]string{
		"text between thematic breaks": "---\n\n" + secret + " is ordinary text.\n\n---\n\n# T\n",
		"unterminated":                 "---\naccount: " + secret + "\n# T\n",
		"malformed yaml":               "---\naccount: [" + secret + "\n---\n# T\n",
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := markdown.Convert([]byte(doc), &out, markdown.WithStripFrontMatter())
			require.ErrorIs(t, err, markdown.ErrFrontMatter)
			assert.Zero(t, out.Len(), "no PDF may be produced")
			assert.NotContains(t, err.Error(), secret)

			require.NoError(t, markdown.Convert([]byte(doc), &out), "without the option the document is ordinary Markdown")
		})
	}
}

func TestFrontMatter_IsPrintedWithAWarningByDefault(t *testing.T) {
	pdf, warnings := convertDoc(t, frontMatter+"\n# Body\n")
	require.Len(t, warnings, 1)
	assert.Equal(t, markdown.WarningFrontMatterVisible, warnings[0].Code)
	assert.Contains(t, warnings[0].String(), "doc.md: front matter: ")
	assert.NotContains(t, warnings[0].String(), secret)

	for _, doc := range []string{"# T\n\n---\n\ntext\n", "---\n\nIntro.\n\n---\n\n# T\n", "---\n\ntext\n"} {
		_, warnings := convertDoc(t, doc)
		assert.Empty(t, warnings, "thematic breaks are not front matter: %q", doc)
	}

	needPDFTools(t)
	assert.Contains(t, pdfText(t, pdf), secret)
}

// --- page numbers -------------------------------------------------------------

func TestPageNumbers_StayClearOfTheText(t *testing.T) {
	needPDFTools(t)
	var code strings.Builder
	for i := 0; i < 240; i++ {
		fmt.Fprintf(&code, "    long_call_%03d(%s); // row %03d\n", i, strings.Repeat("argument_", 12), i)
	}
	pdf, _ := convertDoc(t, "# Title\n\n```c++\n"+code.String()+"```\n", markdown.WithPageNumbers(),
		markdown.WithHeader(markdown.Header{Title: "Synthetic Header"}))

	pages := pdfPages(t, pdf)
	require.Greater(t, pages, 3)

	text := pdfText(t, pdf)
	for i := 0; i < 240; i++ {
		assert.Equal(t, 1, strings.Count(text, fmt.Sprintf("long_call_%03d(", i)), "row %d must appear exactly once", i)
	}
	assert.Equal(t, pages, strings.Count(text, "Synthetic Header"), "the repeated header appears once per page")
	assert.Contains(t, text, fmt.Sprintf("Page %d of %d", pages, pages))

	// Geometry: every word box lies on the page, and body words stay above the
	// footer band reserved by the bottom margin.
	bbox := pdfText(t, pdf, "-bbox")
	pageRE := regexp.MustCompile(`<page width="([\d.]+)" height="([\d.]+)">`)
	wordRE := regexp.MustCompile(`<word xMin="([\d.]+)" yMin="([\d.]+)" xMax="([\d.]+)" yMax="([\d.]+)">([^<]*)</word>`)
	var width, height float64
	words := 0
	for _, line := range strings.Split(bbox, "\n") {
		if m := pageRE.FindStringSubmatch(line); m != nil {
			width, _ = strconv.ParseFloat(m[1], 64)
			height, _ = strconv.ParseFloat(m[2], 64)
			continue
		}
		m := wordRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		words++
		x1, _ := strconv.ParseFloat(m[1], 64)
		y1, _ := strconv.ParseFloat(m[2], 64)
		x2, _ := strconv.ParseFloat(m[3], 64)
		y2, _ := strconv.ParseFloat(m[4], 64)
		require.GreaterOrEqual(t, x1, 0.0)
		require.LessOrEqual(t, x2, width-20/25.4*72+1, "word %q extends past the right margin", m[5])
		require.GreaterOrEqual(t, y1, 0.0)
		require.LessOrEqual(t, y2, height)
		footer := m[5] == "Page" || m[5] == "of" || regexp.MustCompile(`^\d+$`).MatchString(m[5]) && y1 > height-20/25.4*72
		if !footer {
			require.LessOrEqual(t, y2, height-20/25.4*72+1, "body word %q intrudes into the footer band", m[5])
		}
	}
	assert.Greater(t, words, 1000)
}

func TestPageNumbers_AreOffByDefaultAndNeverAlterTheDocument(t *testing.T) {
	needPDFTools(t)
	// "{nb}" is the placeholder fpdf uses for the page count by default.
	doc := "Prose with {nb}.\n\n```php\n$pdf->Cell(0, 10, '{nb}');\n```\n"
	plain, _ := convertDoc(t, doc)
	assert.NotContains(t, pdfText(t, plain), "Page 1")

	numbered, _ := convertDoc(t, doc, markdown.WithPageNumbers())
	text := pdfText(t, numbered, "-layout")
	assert.Contains(t, text, "Page 1 of 1")
	assert.Contains(t, text, "Prose with {nb}.")
	assert.Contains(t, text, "'{nb}'")
}

// --- faithful content -----------------------------------------------------------

func TestCode_MarkupInsideCodeStaysLiteral(t *testing.T) {
	needPDFTools(t)
	code := "---\nkey: \"value\"\n---\n" +
		"# Not a heading\n<script>alert(1)</script>\n<span color=\"red\">not styled</span>\n" +
		"![img](http://example.invalid/x.png) [link](http://example.invalid)\n" +
		"| a | b |\n|---|---|\n**bold?** `tick` \\*star\\* &amp; &lt;\n<!-- comment -->\nCODE_END"
	pdf, warnings := convertDoc(t, "```text\n"+code+"\n```\n")
	assert.Empty(t, warnings)

	text := pdfText(t, pdf, "-layout")
	for _, want := range []string{
		`key: "value"`, "# Not a heading", "<script>alert(1)</script>", `<span color="red">not styled</span>`,
		"![img](http://example.invalid/x.png)", "| a | b |", "|---|---|", "**bold?** `tick` \\*star\\* &amp; &lt;", "<!-- comment -->", "CODE_END",
	} {
		assert.Contains(t, text, want, "code must be shown exactly as written")
	}
}

// squash removes all whitespace so visually wrapped text can be compared with
// its unwrapped source.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }

func TestCode_LongLinesTabsAndBlankLinesLoseNothing(t *testing.T) {
	needPDFTools(t)
	long := "LONG_START_" + strings.Repeat("(ab|cd)*", 30) + "_LONG_MIDDLE_" + strings.Repeat("x", 120) + "_LONG_END"
	code := "int main() {\n" +
		"\tint tabbed = 1; // TAB_SENTINEL\n" +
		"\n" +
		"    const char* s = \"" + strings.Repeat("long_string_", 14) + "STRING_END\";\n" +
		"    // " + strings.Repeat("comment_word ", 14) + "COMMENT_END\n" +
		"}\n"
	pdf, warnings := convertDoc(t, "```text\n"+long+"\n```\n\n```c++\n"+code+"```\n")
	assert.Empty(t, warnings)

	flat := squash(pdfText(t, pdf))
	for _, want := range []string{squash(long), "inttabbed=1;//TAB_SENTINEL", "STRING_END\";", "COMMENT_END", squash(strings.Repeat("long_string_", 14))} {
		assert.Contains(t, flat, want)
	}
	assert.Less(t, strings.Index(flat, "LONG_START_"), strings.Index(flat, "_LONG_MIDDLE_"))
	assert.Less(t, strings.Index(flat, "_LONG_MIDDLE_"), strings.Index(flat, "_LONG_END"))
}

func TestCode_UnsupportedCharactersAreReported(t *testing.T) {
	needPDFTools(t)
	code := "// rocket \U0001F680 and family \U0001F468‍\U0001F469‍\U0001F467 and CJK 中\n" +
		"const char* ok = \"señal ñ é → ✓\";\n" +
		"int tail = 1; // TAIL_SENTINEL"
	pdf, warnings := convertDoc(t, frontMatter+"\n```c++ title=\"main.cpp\"\n"+code+"\n```\n", markdown.WithStripFrontMatter())

	require.Len(t, warnings, 1)
	w := warnings[0]
	assert.Equal(t, markdown.WarningUnsupportedCharacters, w.Code)
	assert.Contains(t, w.File, "doc.md")
	assert.Equal(t, `code block 1 ("main.cpp"), line 8`, w.Location, "lines are counted in the original file")
	assert.Contains(t, w.Message, "U+1F680")
	assert.NotContains(t, w.String(), "señal", "warnings must not quote the code")
	assert.NotContains(t, w.String(), "TAIL_SENTINEL")

	text := pdfText(t, pdf)
	assert.Contains(t, text, "señal ñ é →", "ordinary BMP characters render normally")
	assert.Contains(t, text, "TAIL_SENTINEL")
}

func TestProse_EmojiAndEscapes(t *testing.T) {
	doc := "# Title 👍 \\(ok\\)\n\nParagraph with ✅ and 😀 and &amp; entity and [link \\(text\\)](http://example.invalid).\n\n| a | b |\n|---|---|\n| 😀 | \\| pipe |\n"
	pdf, warnings := convertDoc(t, doc)
	assert.Empty(t, warnings, "emoji in prose are drawn as images and never warned about")
	assertPDFValid(t, pdf)

	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed: the prose text assertions were NOT run")
	}
	text := pdfText(t, pdf, "-layout")
	assert.Contains(t, text, "Title")
	assert.Contains(t, text, "(ok)")
	assert.Contains(t, text, "& entity")
	assert.Contains(t, text, "link (text)")
	assert.Contains(t, text, "| pipe", "an escaped pipe in a table cell displays as a pipe")
	assert.NotContains(t, text, `\(`)
}

func TestWarningHandler_IsOptional(t *testing.T) {
	var got []markdown.Warning
	var out bytes.Buffer
	require.NoError(t, markdown.Convert([]byte("```go\nx := \"\U0001F600\"\n```\n"), &out,
		markdown.WithWarningHandler(func(w markdown.Warning) { got = append(got, w) })))
	require.Len(t, got, 1)
	assert.Empty(t, got[0].File, "Convert has no file name")
	assert.Equal(t, "code block 1, line 2", got[0].Location)

	// Without a handler warnings are simply discarded and conversion succeeds.
	out.Reset()
	require.NoError(t, markdown.Convert([]byte("```go\nx := \"\U0001F600\"\n```\n"), &out))
}

// --- ConvertFile output safety ---------------------------------------------------

func TestConvertFile_ReplacesTheOutputAndKeepsItsPermissions(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "a.md"), filepath.Join(dir, "a.pdf")
	writeFile(t, in, "# Plain\n")
	writeFile(t, out, "stale content")
	require.NoError(t, os.Chmod(out, 0o640))
	require.NoError(t, markdown.ConvertFile(in, out))
	assertPDFValid(t, out)

	// A new file gets the same permissions as any other file the user creates.
	fresh := filepath.Join(dir, "fresh.pdf")
	require.NoError(t, markdown.ConvertFile(in, fresh))
	reference, err := os.Create(filepath.Join(dir, "reference"))
	require.NoError(t, err)
	require.NoError(t, reference.Close())
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o640), mode(t, out))
		assert.Equal(t, mode(t, reference.Name()), mode(t, fresh))
	}
	assertNoTempFiles(t, dir)
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode().Perm()
}

func TestConvertFile_FailedConversionKeepsThePreviousPDF(t *testing.T) {
	dir := t.TempDir()
	good, bad, out := filepath.Join(dir, "good.md"), filepath.Join(dir, "bad.md"), filepath.Join(dir, "out.pdf")
	writeFile(t, good, "# Good\n")
	writeFile(t, bad, "---\ntags: [oops\n---\n")
	require.NoError(t, markdown.ConvertFile(good, out))
	before, _ := os.ReadFile(out)

	require.Error(t, markdown.ConvertFile(bad, out, markdown.WithStripFrontMatter()))
	after, _ := os.ReadFile(out)
	assert.Equal(t, before, after)

	require.Error(t, markdown.ConvertFile(bad, filepath.Join(dir, "new.pdf"), markdown.WithStripFrontMatter()))
	assert.NoFileExists(t, filepath.Join(dir, "new.pdf"))
	require.Error(t, markdown.ConvertFile(good, filepath.Join(dir, "no-such-dir", "x.pdf")))
	require.Error(t, markdown.ConvertFile(good, dir), "a directory is not an output file")
	assertNoTempFiles(t, dir)
}

func TestConvertFile_WritesThroughSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	dir, elsewhere := t.TempDir(), t.TempDir()
	in := filepath.Join(dir, "a.md")
	writeFile(t, in, "# Plain\n")
	writeFile(t, filepath.Join(elsewhere, "existing.pdf"), "stale")

	for _, name := range []string{"existing.pdf", "missing.pdf"} {
		link, target := filepath.Join(dir, name), filepath.Join(elsewhere, name)
		require.NoError(t, os.Symlink(target, link))
		require.NoError(t, markdown.ConvertFile(in, link))
		info, err := os.Lstat(link)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link itself is kept")
		assertPDFValid(t, target)
	}
	assertNoTempFiles(t, dir)
	assertNoTempFiles(t, elsewhere)
}

func TestConvertFile_NeverOverwritesItsOwnInput(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "doc.md")
	writeFile(t, in, "# Precious\n")
	paths := []string{in}
	if runtime.GOOS != "windows" {
		hard, soft := filepath.Join(dir, "hard.pdf"), filepath.Join(dir, "soft.pdf")
		require.NoError(t, os.Link(in, hard))
		require.NoError(t, os.Symlink(in, soft))
		paths = append(paths, hard, soft)
	}
	for _, out := range paths {
		require.ErrorContains(t, markdown.ConvertFile(in, out), "is the input file")
		data, _ := os.ReadFile(in)
		assert.Equal(t, "# Precious\n", string(data))
	}
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), ".md2pdf-"), "temporary file %q left behind", e.Name())
	}
}
