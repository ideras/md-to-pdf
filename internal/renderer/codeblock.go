package renderer

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"codeberg.org/go-pdf/fpdf"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"github.com/ideras/md-to-pdf/internal/fonts"
)

// Code block presentation.
//
// Every code path (highlighted, plain text, unknown language, indented) goes
// through one pipeline:
//
//	source text → styled runs → logical lines of cells → tab expansion →
//	wrapping into visual lines → drawing
//
// Cells are single characters with a syntax-highlighting style. Tabs are
// expanded to tab stops and long lines are wrapped on the cell grid, so no
// character is ever clipped, dropped, duplicated or reordered. Everything up to
// drawing is pure and unit-tested without a PDF.
const (
	// codeTabWidth is the tab-stop interval, in monospace columns.
	codeTabWidth = 4
	// codeBoxInset is the distance between the page margin and the code box. The
	// continuation marker is drawn inside this strip, outside the code text.
	codeBoxInset = 4.0
	// codePadX is the horizontal padding between the box edge and the text.
	codePadX = 1.0
	// codeFontSize is the monospace size used for code.
	codeFontSize = fontSize - 2
)

// codeCell is one character of code together with its highlighting style.
type codeCell struct {
	r    rune
	tt   chroma.TokenType
	cols int // monospace columns occupied: 0 for combining marks, otherwise 1
}

// visualLine is one drawn line. continuation is true when it continues the
// source's previous line rather than starting a new one.
type visualLine struct {
	cells        []codeCell
	logical      int
	continuation bool
}

func (v visualLine) text() string {
	var b strings.Builder
	for _, c := range v.cells {
		b.WriteRune(c.r)
	}
	return b.String()
}

// styledRun is a stretch of source text sharing one highlighting style.
type styledRun struct {
	text string
	tt   chroma.TokenType
}

// --- glyph coverage -------------------------------------------------------

var (
	monoOnce    sync.Once
	monoFont    *sfnt.Font
	monoCellAdv fixed.Int26_6
)

func loadMonoMetrics() {
	f, err := sfnt.Parse(fonts.Mono)
	if err != nil {
		return
	}
	var buf sfnt.Buffer
	idx, err := f.GlyphIndex(&buf, '0')
	if err != nil || idx == 0 {
		return
	}
	adv, err := f.GlyphAdvance(&buf, idx, fixed.I(int(f.UnitsPerEm())), font.HintingNone)
	if err != nil || adv <= 0 {
		return
	}
	monoFont, monoCellAdv = f, adv
}

// monoGlyph reports whether the embedded monospace font can draw r and how many
// columns it occupies. If the font cannot be inspected, everything in the Basic
// Multilingual Plane is assumed drawable.
func monoGlyph(buf *sfnt.Buffer, r rune) (present bool, cols int) {
	monoOnce.Do(loadMonoMetrics)
	if monoFont == nil {
		return r <= 0xFFFF, 1
	}
	idx, err := monoFont.GlyphIndex(buf, r)
	if err != nil || idx == 0 {
		return false, 0
	}
	adv, err := monoFont.GlyphAdvance(buf, idx, fixed.I(int(monoFont.UnitsPerEm())), font.HintingNone)
	if err != nil || adv == 0 {
		return true, 0
	}
	cols = int((adv + monoCellAdv/2) / monoCellAdv)
	if cols < 1 {
		cols = 1
	}
	return true, cols
}

// isInvisibleFormat reports characters that have no visible shape of their own:
// joiners, variation selectors, bidi marks and similar format characters. When
// the font cannot draw them they are omitted instead of being replaced by a
// visible placeholder, which would add a character the author never typed.
func isInvisibleFormat(r rune) bool {
	switch {
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF: // variation selectors
		return true
	case r == 0x034F: // combining grapheme joiner
		return true
	}
	return unicode.Is(unicode.Cf, r)
}

// sanitizeStats records characters that could not be drawn faithfully.
type sanitizeStats struct {
	replaced  int    // drawn as U+FFFD
	omitted   int    // invisible format characters left out
	invalid   int    // invalid UTF-8 bytes drawn as U+FFFD
	codepoint []rune // distinct affected code points, first-seen order (capped)
	firstLine int    // zero-based logical line of the first affected character
}

const maxReportedCodepoints = 6

func (s *sanitizeStats) any() bool { return s.replaced+s.omitted+s.invalid > 0 }

func (s *sanitizeStats) note(r rune, line int) {
	if !s.any() {
		s.firstLine = line
	}
	for _, seen := range s.codepoint {
		if seen == r {
			return
		}
	}
	if len(s.codepoint) < maxReportedCodepoints {
		s.codepoint = append(s.codepoint, r)
	}
}

// summary describes the substitutions without quoting any text.
func (s *sanitizeStats) summary() string {
	var parts []string
	if s.replaced > 0 {
		parts = append(parts, fmt.Sprintf("%d character(s) that the code font cannot draw were replaced by U+FFFD", s.replaced))
	}
	if s.invalid > 0 {
		parts = append(parts, fmt.Sprintf("%d invalid UTF-8 byte(s) were replaced by U+FFFD", s.invalid))
	}
	if s.omitted > 0 {
		parts = append(parts, fmt.Sprintf("%d invisible formatting character(s) were omitted", s.omitted))
	}
	out := strings.Join(parts, "; ")
	if len(s.codepoint) > 0 {
		ids := make([]string, len(s.codepoint))
		for i, r := range s.codepoint {
			ids[i] = fmt.Sprintf("U+%04X", r)
		}
		out += " (" + strings.Join(ids, ", ") + ")"
	}
	return out
}

// --- building cells ---------------------------------------------------------

// buildCodeLines splits styled runs into logical lines of cells. Characters the
// font cannot draw are replaced or omitted and counted in stats. Tabs are kept
// as tab cells; expandTabs resolves them. Text must already use "\n" line
// endings.
func buildCodeLines(runs []styledRun) (lines [][]codeCell, stats sanitizeStats) {
	var buf sfnt.Buffer
	var current []codeCell
	for _, run := range runs {
		for i := 0; i < len(run.text); {
			r, size := utf8.DecodeRuneInString(run.text[i:])
			i += size
			switch {
			case r == '\n':
				lines = append(lines, current)
				current = nil
			case r == '\t':
				current = append(current, codeCell{r: '\t', tt: run.tt, cols: 1})
			case r == utf8.RuneError && size == 1:
				stats.note(utf8.RuneError, len(lines))
				stats.invalid++
				current = append(current, codeCell{r: '�', tt: run.tt, cols: 1})
			default:
				present, cols := false, 0
				if r <= 0xFFFF {
					present, cols = monoGlyph(&buf, r)
				}
				switch {
				case present:
					current = append(current, codeCell{r: r, tt: run.tt, cols: cols})
				case isInvisibleFormat(r):
					stats.note(r, len(lines))
					stats.omitted++
				default:
					stats.note(r, len(lines))
					stats.replaced++
					current = append(current, codeCell{r: '�', tt: run.tt, cols: 1})
				}
			}
		}
	}
	return append(lines, current), stats
}

// expandTabs replaces tab cells with spaces up to the next tab stop. The
// expansion exists only in the PDF layout; the source is never modified.
func expandTabs(cells []codeCell, tabWidth int) []codeCell {
	hasTab := false
	for _, c := range cells {
		if c.r == '\t' {
			hasTab = true
			break
		}
	}
	if !hasTab {
		return cells
	}
	if tabWidth < 1 {
		tabWidth = 1
	}
	out := make([]codeCell, 0, len(cells)+tabWidth)
	col := 0
	for _, c := range cells {
		if c.r != '\t' {
			out = append(out, c)
			col += c.cols
			continue
		}
		n := tabWidth - col%tabWidth
		for k := 0; k < n; k++ {
			out = append(out, codeCell{r: ' ', tt: c.tt, cols: 1})
		}
		col += n
	}
	return out
}

func isBlankCell(c codeCell) bool { return c.r == ' ' }

func cellCols(cells []codeCell) int {
	n := 0
	for _, c := range cells {
		n += c.cols
	}
	return n
}

// wrapCodeLine partitions one logical line into visual lines of at most
// maxCols columns. The partition is lossless: concatenating the result
// reproduces the input exactly, and whitespace is never consumed as a separator.
// A line breaks after a run of spaces when that lets the next word start a new
// line intact; words longer than a line, and runs with no usable space, are cut
// at the column limit so every character stays visible.
func wrapCodeLine(cells []codeCell, maxCols int) [][]codeCell {
	if maxCols < 1 {
		maxCols = 1
	}
	if len(cells) == 0 {
		return [][]codeCell{nil}
	}
	var out [][]codeCell
	for start := 0; start < len(cells); {
		end, used := start, 0
		for end < len(cells) && used+cells[end].cols <= maxCols {
			used += cells[end].cols
			end++
		}
		if end == len(cells) {
			out = append(out, cells[start:])
			break
		}
		if end == start {
			end = start + 1
		}
		// Keep combining marks with the character they modify.
		for end > start+1 && cells[end].cols == 0 {
			end--
		}
		end = preferWordBoundary(cells, start, end, maxCols)
		out = append(out, cells[start:end])
		start = end
	}
	return out
}

// preferWordBoundary moves a line break back to just after the last run of
// spaces when the cut would otherwise fall inside a word that fits on a line of
// its own. cells[end] is the first cell that did not fit.
func preferWordBoundary(cells []codeCell, start, end, maxCols int) int {
	if isBlankCell(cells[end]) || isBlankCell(cells[end-1]) {
		return end
	}
	j := end - 1
	for j > start && !isBlankCell(cells[j]) {
		j--
	}
	if j <= start || !isBlankCell(cells[j]) {
		return end
	}
	hasContent := false
	for _, c := range cells[start:j] {
		if !isBlankCell(c) {
			hasContent = true
			break
		}
	}
	if !hasContent {
		return end // only indentation precedes the word
	}
	wordEnd := j + 1
	for wordEnd < len(cells) && !isBlankCell(cells[wordEnd]) {
		wordEnd++
	}
	if cellCols(cells[j+1:wordEnd]) > maxCols {
		return end // the word cannot fit anywhere; fill this line instead
	}
	return j + 1
}

// layoutCode expands tabs and wraps every logical line.
func layoutCode(lines [][]codeCell, maxCols, tabWidth int) []visualLine {
	var out []visualLine
	for i, line := range lines {
		for k, vis := range wrapCodeLine(expandTabs(line, tabWidth), maxCols) {
			out = append(out, visualLine{cells: vis, logical: i, continuation: k > 0})
		}
	}
	return out
}

// --- highlighting -------------------------------------------------------------

// highlightRuns tokenises code with the lexer for lang. It succeeds only when
// the tokens reproduce the source exactly, so highlighting can never alter what
// the author wrote; otherwise the caller falls back to plain text.
func highlightRuns(lang, code string) (runs []styledRun, ok bool) {
	if lang == "" {
		return nil, false
	}
	defer func() {
		if recover() != nil {
			runs, ok = nil, false
		}
	}()
	lexer := lexers.Get(lang)
	if lexer == nil {
		return nil, false
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, code)
	if err != nil {
		return nil, false
	}
	var joined strings.Builder
	for _, token := range it.Tokens() {
		if token.Value == "" {
			continue
		}
		joined.WriteString(token.Value)
		runs = append(runs, styledRun{text: token.Value, tt: token.Type})
	}
	switch got := joined.String(); got {
	case code:
		return runs, len(runs) > 0
	case code + "\n":
		// Some lexers append a final newline; drop only that one.
		last := &runs[len(runs)-1]
		last.text = strings.TrimSuffix(last.text, "\n")
		if last.text == "" {
			runs = runs[:len(runs)-1]
		}
		return runs, len(runs) > 0
	}
	return nil, false
}

// normalizeCodeNewlines converts CRLF and lone CR line endings to LF.
func normalizeCodeNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// --- rendering ----------------------------------------------------------------

// codeBlockInfo identifies a code block in warnings without quoting it.
type codeBlockInfo struct {
	index     int    // 1-based block number in the document
	title     string // from the fence's title="..." attribute, if any
	firstLine int    // document line of the first content line, or 0
}

func (i codeBlockInfo) location(logicalLine int) string {
	where := fmt.Sprintf("code block %d", i.index)
	if i.title != "" {
		where += fmt.Sprintf(" (%q)", i.title)
	}
	if i.firstLine > 0 {
		where += fmt.Sprintf(", line %d", i.firstLine+logicalLine)
	}
	return where
}

// placedCodeLine records where a visual line was drawn. It exists so tests can
// assert geometry (bounds, pagination) without parsing PDF output.
type placedCodeLine struct {
	Page         int
	X, Y, W, H   float64
	Text         string
	Logical      int
	Continuation bool
}

// codeBlockGap is the space above and below a code block.
const codeBlockGap = 4.0

func (r *renderer) renderCode(lang, code string, info codeBlockInfo) {
	code = normalizeCodeNewlines(code)
	if code == "" {
		return
	}
	runs, highlighted := highlightRuns(lang, code)
	if !highlighted {
		runs = []styledRun{{text: code, tt: chroma.Text}}
	}
	logical, stats := buildCodeLines(runs)

	if stats.any() {
		r.warn(Warning{
			Code:     WarningUnsupportedCharacters,
			Location: info.location(stats.firstLine),
			Message:  stats.summary(),
		})
	}

	r.pdf.Ln(codeBlockGap)
	r.pdf.SetFont(monoFontFamily, "", codeFontSize)
	cellW := r.pdf.GetStringWidth("0")
	boxX := marginLeft + codeBoxInset
	boxW := r.width - 2*codeBoxInset
	maxCols := int((boxW-2*codePadX)/cellW + 1e-6)

	r.drawCodeLines(layoutCode(logical, maxCols, codeTabWidth), cellW, boxX, boxW)

	r.pdf.SetTextColor(0, 0, 0)
	r.pdf.SetFont(defFontFamily, "", fontSize)
	r.pdf.Ln(codeBlockGap)
}

// ensureRoom starts a new page when h millimetres do not fit above the bottom
// margin (which also reserves the footer).
func (r *renderer) ensureRoom(h float64) {
	_, bottom := r.pdf.GetAutoPageBreak()
	_, pageH := r.pdf.GetPageSize()
	if r.pdf.GetY()+h > pageH-bottom {
		r.pdf.AddPage()
	}
}

func (r *renderer) drawCodeLines(lines []visualLine, cellW, boxX, boxW float64) {
	cellMargin := r.pdf.GetCellMargin()
	lineWidth := r.pdf.GetLineWidth()
	r.pdf.SetCellMargin(0)
	defer func() {
		r.pdf.SetCellMargin(cellMargin)
		r.pdf.SetLineWidth(lineWidth)
	}()

	for _, line := range lines {
		// Decide the page before drawing so a line is never split or clipped.
		r.ensureRoom(lineHeight)
		x, y := boxX+codePadX, r.pdf.GetY()

		r.pdf.SetFillColor(248, 249, 250)
		r.pdf.Rect(boxX, y, boxW, lineHeight, "F")

		for _, run := range groupCells(line.cells) {
			w := float64(run.cols) * cellW
			if !run.blank {
				cr, cg, cb := tokenColor(run.tt)
				r.pdf.SetTextColor(cr, cg, cb)
				r.pdf.SetXY(x, y)
				r.pdf.CellFormat(w, lineHeight, run.text, "", 0, "L", false, 0, "")
			}
			x += w
		}
		if line.continuation {
			r.drawContinuationMarker(y)
		}
		if r.codeTrace != nil {
			r.codeTrace(placedCodeLine{
				Page: r.pdf.PageNo(), X: boxX + codePadX, Y: y,
				W: x - (boxX + codePadX), H: lineHeight, Text: line.text(),
				Logical: line.logical, Continuation: line.continuation,
			})
		}
		r.pdf.SetXY(boxX, y+lineHeight)
	}
}

// drawContinuationMarker draws a small grey hook arrow in the strip between the
// page margin and the code box. It is vector artwork, not text, so it never
// appears in copied or extracted text and cannot be confused with the code.
func (r *renderer) drawContinuationMarker(y float64) {
	const grey = 150
	x := marginLeft + 0.8
	mid := y + lineHeight*0.55
	r.pdf.SetDrawColor(grey, grey+6, grey+12)
	r.pdf.SetFillColor(grey, grey+6, grey+12)
	r.pdf.SetLineWidth(0.25)
	r.pdf.Line(x, y+1.0, x, mid)
	r.pdf.Line(x, mid, x+1.7, mid)
	r.pdf.Polygon([]fpdf.PointType{{X: x + 2.4, Y: mid}, {X: x + 1.5, Y: mid - 0.7}, {X: x + 1.5, Y: mid + 0.7}}, "F")
}

type cellRun struct {
	text  string
	tt    chroma.TokenType
	cols  int
	blank bool
}

// groupCells merges neighbouring cells with the same style so each run is drawn
// with one text operation.
func groupCells(cells []codeCell) []cellRun {
	var runs []cellRun
	var b strings.Builder
	flush := func(tt chroma.TokenType, cols int) {
		if b.Len() == 0 {
			return
		}
		text := b.String()
		runs = append(runs, cellRun{text: text, tt: tt, cols: cols, blank: strings.Trim(text, " ") == ""})
		b.Reset()
	}
	var tt chroma.TokenType
	cols := 0
	for i, c := range cells {
		if i > 0 && c.tt != tt {
			flush(tt, cols)
			cols = 0
		}
		tt = c.tt
		b.WriteRune(c.r)
		cols += c.cols
	}
	flush(tt, cols)
	return runs
}
