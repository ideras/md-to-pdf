package renderer

import (
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"

	"github.com/ideras/md-to-pdf/internal/emoji"
)

// --- table data structures ---

// cellSegment is a run of text inside a table cell. mono=true marks an
// inline code span, which is rendered with the monospace font at a slightly
// smaller size. Plain text segments are rendered with the cell's body font
// (bold for header cells) and may contain emoji, which render as inline images.
type cellSegment struct {
	text       string
	mono       bool
	color      *[3]int
	background *[3]int
	fontFamily string  // empty means inherited/default
	scale      float64 // font-size factor inside <sub>/<sup>; 0 means full size
}

func (seg cellSegment) style() inlineStyle {
	color := [3]int{}
	set := seg.color != nil
	if set {
		color = *seg.color
	}
	return inlineStyle{textColor: color, textColorSet: set, background: cloneColor(seg.background), fontFamily: seg.fontFamily}
}

func cellSegmentFromStyle(text string, mono bool, style inlineStyle) cellSegment {
	var color *[3]int
	if style.textColorSet {
		value := style.textColor
		color = &value
	}
	return cellSegment{text: text, mono: mono, color: color, background: cloneColor(style.background), fontFamily: style.fontFamily}
}

func sameCellStyle(a, b cellSegment) bool {
	return a.mono == b.mono && a.scale == b.scale && sameInlineStyle(a.style(), b.style())
}

// appendText remains a convenient unstyled helper for table tests and callers.
func (c *tableCell) appendText(s string) { c.appendStyledText(s, inlineStyle{fontFamily: "default"}) }

func (c *tableCell) appendStyledText(s string, style inlineStyle) {
	if s == "" {
		return
	}
	seg := cellSegmentFromStyle(s, false, style)
	seg.scale = c.scriptScale()
	if n := len(c.segments); n > 0 && sameCellStyle(c.segments[n-1], seg) {
		c.segments[n-1].text += s
		return
	}
	c.segments = append(c.segments, seg)
}

// appendCode remains a convenient unstyled helper for table tests and callers.
func (c *tableCell) appendCode(s string) { c.appendStyledCode(s, inlineStyle{fontFamily: "default"}) }

func (c *tableCell) appendStyledCode(s string, style inlineStyle) {
	if s == "" {
		return
	}
	seg := cellSegmentFromStyle(s, true, style)
	seg.scale = c.scriptScale()
	if n := len(c.segments); n > 0 && sameCellStyle(c.segments[n-1], seg) {
		c.segments[n-1].text += s
		return
	}
	c.segments = append(c.segments, seg)
}

type tableCell struct {
	segments    []cellSegment
	align       string // "L", "C", "R"
	isHeader    bool
	scriptDepth int // number of <sub>/<sup> tags currently open in the cell
}

// nestScript tracks an opening or closing <sub>/<sup> tag. The depth belongs to
// the cell, so a tag left open cannot shrink the text of the cells after it.
func (c *tableCell) nestScript(closing bool) {
	if !closing {
		c.scriptDepth++
	} else if c.scriptDepth > 0 {
		c.scriptDepth--
	}
}

// scriptScale is the font-size factor of text buffered now; 0 means full size.
func (c *tableCell) scriptScale() float64 {
	if c.scriptDepth == 0 {
		return 0
	}
	return math.Pow(scriptFontScale, float64(c.scriptDepth))
}

type tableRow struct {
	cells []tableCell
}

type tableData struct {
	rows      []tableRow
	alignMode string // alignment for the full table
	colWidths []float64
	// headingsAbove is the space taken by the headings directly above the table,
	// which have to stay on the page where the table starts.
	headingsAbove float64
	// repeatedHeaderPages records the page numbers on which the table's header
	// row was re-drawn after a page break. Test seam for page-span diagnostics.
	repeatedHeaderPages []int
}

// tableLayout is the geometry shared by all rows of a table.
type tableLayout struct {
	numCols      int
	colWidths    []float64
	xStart       float64
	cellPadX     float64
	cellPadY     float64
	lineH        float64
	headerIdx    int // index of the header row, -1 without one
	header       wrappedTableRow
	headerH      float64 // 0 without a header row
	repeatHeader bool    // redraw the header on continuation pages
}

func (l *tableLayout) rowHeight(lines int) float64 {
	return float64(lines)*l.lineH + 2*l.cellPadY
}

func (l *tableLayout) totalWidth() float64 {
	total := 0.0
	for _, w := range l.colWidths {
		total += w
	}
	return total
}

// wrappedTableRow is a table row whose cells are wrapped to the column widths.
type wrappedTableRow struct {
	tableRow
	idx       int
	lines     [][][]cellSegment // per column, per line
	lineCount int               // lines of the tallest cell, at least 1
}

// placedTableLine records where one wrapped line of a table cell was drawn. It
// exists so tests can check pagination without parsing the PDF.
type placedTableLine struct {
	Page           int
	Row, Col, Line int
	Y, H           float64
	Text           string
}

func (row *tableRow) cell(col int) tableCell {
	if col < len(row.cells) {
		return row.cells[col]
	}
	return tableCell{}
}

// wrapTableRow wraps every cell of row idx to its column width.
func (r *renderer) wrapTableRow(data *tableData, layout *tableLayout, idx int) wrappedTableRow {
	row := wrappedTableRow{tableRow: data.rows[idx], idx: idx, lines: make([][][]cellSegment, layout.numCols), lineCount: 1}
	for col := range row.lines {
		cell := row.cell(col)
		row.lines[col] = r.wrapCellSegments(&cell, layout.colWidths[col]-2*layout.cellPadX)
		row.lineCount = max(row.lineCount, len(row.lines[col]))
	}
	return row
}

// drawTableRowLines paints count wrapped lines of a row, beginning with line
// first, as a box whose top is at y. A row that fits on the page is drawn with
// one call; a taller one is drawn as one slice per page, and cells that have no
// lines left stay blank. row.idx drives the alternating background of body
// cells; header cells always use the header fill.
func (r *renderer) drawTableRowLines(row wrappedTableRow, layout *tableLayout, first, count int, y float64) {
	x := layout.xStart
	for col, width := range layout.colWidths {
		cell := row.cell(col)
		if cell.isHeader {
			r.pdf.SetFont(defFontFamily, "B", r.tableBodyFontSize())
			r.pdf.SetFillColor(222, 235, 247) // subtle blue header background
			r.pdf.SetTextColor(44, 62, 80)    // dark slate text
		} else {
			r.pdf.SetFont(defFontFamily, "", r.tableBodyFontSize())
			// Alternate row background — skip for header (uses its own fill)
			if row.idx%2 == 0 {
				r.pdf.SetFillColor(255, 255, 255)
			} else {
				r.pdf.SetFillColor(245, 247, 250)
			}
			r.pdf.SetTextColor(51, 51, 51) // dark gray body text
		}

		// Cell background, with an optional outline.
		drawMode := "FD"
		if r.tableStyle.Borderless {
			drawMode = "F"
		}
		r.pdf.Rect(x, y, width, layout.rowHeight(count), drawMode)

		// Cell text (wrapped).
		for i := first; i < min(first+count, len(row.lines[col])); i++ {
			line := row.lines[col][i]
			lineY := y + layout.cellPadY + float64(i-first)*layout.lineH
			r.drawCellSegmentsLine(x+layout.cellPadX, lineY, width-2*layout.cellPadX, cell.align, cell.isHeader, line)
			if r.tableTrace != nil {
				var text strings.Builder
				for _, seg := range line {
					text.WriteString(seg.text)
				}
				r.tableTrace(placedTableLine{Page: r.pdf.PageNo(), Row: row.idx, Col: col, Line: i, Y: lineY, H: layout.lineH, Text: text.String()})
			}
		}

		x += width
	}
}

// --- table handlers ---

func (r *renderer) handleTableEnter(node *extast.Table) {
	r.inTable = true
	r.tableData = &tableData{
		alignMode:     "L",
		headingsAbove: r.headingsAbove(node),
	}
}

func (r *renderer) handleTableExit() {
	r.renderTable()
	r.inTable = false
	r.tableData = nil
}

func (r *renderer) handleTableRowEnter() {
	r.curRow = &tableRow{}
}

func (r *renderer) handleTableRowExit() {
	if r.curRow != nil {
		r.tableData.rows = append(r.tableData.rows, *r.curRow)
	}
	r.curRow = nil
}

func (r *renderer) handleTableCellEnter(node *extast.TableCell) {
	dir := "L"
	switch node.Alignment {
	case extast.AlignRight:
		dir = "R"
	case extast.AlignCenter:
		dir = "C"
	}
	r.curCell = &tableCell{
		align:    dir,
		isHeader: false, // we detect header via TableHead wrapper
	}
	// Check if this cell's parent is a TableHeader
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		if _, ok := parent.(*extast.TableHeader); ok {
			r.curCell.isHeader = true
			break
		}
	}
}

func (r *renderer) handleTableCellExit() {
	if r.curCell != nil && r.curRow != nil {
		r.curRow.cells = append(r.curRow.cells, *r.curCell)
	}
	r.curCell = nil
}

const (
	// tableGap is the space above and below a table.
	tableGap = 4.0

	// minSplitLines is the number of lines of a row taller than a page that must
	// fit below the cursor for the row to start there.
	minSplitLines = 3

	// layoutTolerance absorbs floating-point error when testing whether
	// something fits.
	layoutTolerance = 1e-6
)

// layoutTable computes the column widths and the other geometry of a table. It
// returns nil for a table without cells. It changes the current font.
func (r *renderer) layoutTable(data *tableData) *tableLayout {
	// Determine column count from the row with the most cells
	numCols := 0
	for _, row := range data.rows {
		numCols = max(numCols, len(row.cells))
	}
	if numCols == 0 {
		return nil
	}

	cellPadX := fontMM(fontSize) * 1.0
	cellPadY := fontMM(fontSize) * 0.5
	if r.tableStyle.Borderless {
		// Borderless tables do not need room for visible cell outlines, so use
		// tighter padding to give dense reports more space for their content.
		cellPadX = fontMM(r.tableBodyFontSize()) * 0.7
		cellPadY = fontMM(r.tableBodyFontSize()) * 0.4
	}

	// Calculate natural and minimum widths per column.
	// Natural width is content-driven; minimum width protects short columns
	// (e.g. "Puntaje") from collapsing when another column is very wide.
	naturalWidths := make([]float64, numCols)
	minWidths := make([]float64, numCols)
	for i := range minWidths {
		minWidths[i] = minColumnWidth
	}
	// Widths that keep the longest word of each column on one line, or at least
	// the longest part of a word between two break opportunities.
	wordWidths := make([]float64, numCols)
	partWidths := make([]float64, numCols)

	for _, row := range data.rows {
		for i, cell := range row.cells {
			// Include cell padding (2 × cellPadX) plus slack so rounding
			// differences do not force unwanted wraps.
			// Slack scales with the table's actual body font size: using the
			// document default font size here balloons narrow numeric columns
			// when a dense report opts into a smaller table font.
			// Natural width is measured with the regular body font (code spans
			// with the mono font) to mirror the pre-segment behaviour.
			cw := r.cellContentWidth(&cell, false) + fontMM(r.tableBodyFontSize())*3.5
			naturalWidths[i] = max(naturalWidths[i], cw)
			if cell.isHeader {
				// Include cell padding (2 × cellPadX) plus slack so short
				// headers (e.g. "Puntaje") stay on one line. Measured with
				// the bold font so the minimum protects the wider bold glyphs.
				hw := r.cellContentWidth(&cell, true) + fontMM(r.tableBodyFontSize())*4.0
				minWidths[i] = max(minWidths[i], hw)
				continue
			}
			const slack = 0.1
			word, part := r.longestWordWidths(&cell)
			wordWidths[i] = max(wordWidths[i], word+2*cellPadX+slack)
			partWidths[i] = max(partWidths[i], part+2*cellPadX+slack)
		}
	}

	availWidth := r.width - 4
	minWidths = raiseMinimumsForWords(minWidths, wordWidths, partWidths, availWidth)
	for i := range naturalWidths {
		naturalWidths[i] = max(naturalWidths[i], minWidths[i])
	}

	layout := &tableLayout{
		numCols:   numCols,
		colWidths: fitTableColumnWidths(naturalWidths, minWidths, r.tableStyle.ColumnWeights, availWidth),
		xStart:    marginLeft + 2, // left-aligned regardless of width
		cellPadX:  cellPadX,
		cellPadY:  cellPadY,
		lineH:     r.tableLineHeight(),
		headerIdx: slices.IndexFunc(data.rows, func(row tableRow) bool {
			return len(row.cells) > 0 && row.cells[0].isHeader
		}),
	}
	if layout.headerIdx >= 0 {
		layout.header = r.wrapTableRow(data, layout, layout.headerIdx)
		layout.headerH = layout.rowHeight(layout.header.lineCount)
	}
	return layout
}

// rowStartHeight returns the free space a row needs below the cursor to start
// there; with less, the row starts on the next page. pageRoom is the height of
// an empty page. A row that fits on one page is kept whole. A taller one only
// needs room for its first lines, because it continues on the following pages.
// The header row also needs room for the start of the row below it, so it is
// never left alone at the bottom of a page.
func (r *renderer) rowStartHeight(data *tableData, layout *tableLayout, row wrappedTableRow, pageRoom float64) float64 {
	if row.idx > layout.headerIdx {
		pageRoom -= layout.headerH
	}
	if row.idx == layout.headerIdx+1 {
		pageRoom -= data.headingsAbove
	}
	height := layout.rowHeight(row.lineCount)
	if height > pageRoom+layoutTolerance {
		height = layout.rowHeight(min(row.lineCount, minSplitLines))
	}
	if row.idx == layout.headerIdx && row.idx+1 < len(data.rows) {
		next := r.wrapTableRow(data, layout, row.idx+1)
		height += r.rowStartHeight(data, layout, next, pageRoom)
	}
	return height
}

func (r *renderer) renderTable() {
	data := r.tableData
	if data == nil {
		return
	}
	layout := r.layoutTable(data)
	if layout == nil {
		return
	}

	// Spacing before table
	r.pdf.Ln(tableGap)

	if !r.tableStyle.Borderless {
		// Ensure visible borders: set draw colour and line width for the whole table.
		r.pdf.SetDrawColor(120, 120, 120) // medium gray borders
		r.pdf.SetLineWidth(0.3)
	}

	// The table owns its page breaks: rows are measured before they are drawn, so
	// fpdf's per-Write automatic break must not fire mid-row — one cell would
	// otherwise land alone on the next page and leave every following row
	// stranded at the phantom cursor position.
	autoBreak, bottomMargin := r.pdf.GetAutoPageBreak()
	r.pdf.SetAutoPageBreak(false, 0)
	defer r.pdf.SetAutoPageBreak(autoBreak, bottomMargin)

	_, pageH := r.pdf.GetPageSize()
	top, bottom := r.pageContentTop(), pageH-bottomMargin
	// A header that takes more than half of the page would leave too little room
	// for the rows it labels, so it is not repeated.
	layout.repeatHeader = layout.headerIdx >= 0 && layout.headerH <= (bottom-top)/2

	y := r.pdf.GetY()
	newPage := func(rowIdx int) {
		r.pdf.AddPage()
		y = r.pdf.GetY()
		// Repeat the header row on the new page so columns stay labelled.
		if layout.repeatHeader && rowIdx > layout.headerIdx {
			r.drawTableRowLines(layout.header, layout, 0, layout.header.lineCount, y)
			y += layout.headerH
			data.repeatedHeaderPages = append(data.repeatedHeaderPages, r.pdf.PageNo())
		}
	}

	for rowIdx := range data.rows {
		row := r.wrapTableRow(data, layout, rowIdx)

		// Add a page break before the row if needed, unless the page is still
		// empty: then a break would only leave a blank page behind.
		if y+r.rowStartHeight(data, layout, row, bottom-top) > bottom+layoutTolerance {
			if y > top+tableGap+layoutTolerance {
				newPage(rowIdx)
			} else {
				y = top
			}
		}

		// Draw as many lines as the page holds and continue on the next one.
		for first := 0; first < row.lineCount; {
			count := row.lineCount - first
			if y+layout.rowHeight(count) > bottom+layoutTolerance {
				fit := int((bottom - y - 2*layout.cellPadY + layoutTolerance) / layout.lineH)
				count = min(count, max(1, fit))
			}
			r.drawTableRowLines(row, layout, first, count, y)
			y += layout.rowHeight(count)
			first += count
			if first < row.lineCount {
				newPage(rowIdx)
			}
		}
		r.pdf.SetXY(layout.xStart, y)

		// Draw a thicker separator line under the header row.
		isHeaderRow := len(row.cells) > 0 && row.cells[0].isHeader
		if !r.tableStyle.Borderless && isHeaderRow && rowIdx+1 < len(data.rows) {
			r.pdf.SetDrawColor(80, 90, 100) // darker line under header
			r.pdf.SetLineWidth(0.6)
			r.pdf.Line(layout.xStart, y-0.3, layout.xStart+layout.totalWidth(), y-0.3)
			// Restore table border style for data rows.
			r.pdf.SetDrawColor(120, 120, 120)
			r.pdf.SetLineWidth(0.3)
		}
	}

	// Reset colours and font after table
	r.pdf.SetDrawColor(0, 0, 0)
	r.pdf.SetLineWidth(0.2)
	r.pdf.SetTextColor(0, 0, 0)

	// Spacing after table. Restore the enclosing inline span style rather than
	// leaking table body defaults into following content.
	r.pdf.SetFontStyle("")
	r.applyInlineStyle()
	r.pdf.Ln(tableGap)
}

// tableStartHeight measures the space a table needs to start on a page: its
// header row together with the beginning of the first body row.
func (r *renderer) tableStartHeight(node *extast.Table) float64 {
	family, style := r.pdf.GetFontFamily(), r.pdf.GetFontStyle()
	size, _ := r.pdf.GetFontSize()
	defer r.pdf.SetFont(family, style, size)

	// Collect the cells with a copy of the renderer. Cell text is only buffered,
	// so nothing is drawn and the state of r does not change.
	probe := *r
	probe.warnFn = nil
	probe.savedSpanStyles = slices.Clone(r.savedSpanStyles)
	probe.handleTableEnter(node)
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		_ = ast.Walk(child, probe.walk)
	}

	layout := probe.layoutTable(probe.tableData)
	if layout == nil {
		return 0
	}
	_, bottomMargin := r.pdf.GetAutoPageBreak()
	_, pageH := r.pdf.GetPageSize()
	first := probe.wrapTableRow(probe.tableData, layout, 0)
	return tableGap + probe.rowStartHeight(probe.tableData, layout, first, pageH-bottomMargin-r.pageContentTop())
}

// headingsAbove returns the height of the headings directly above a table and of
// the gap that separates them from it, or 0 when there is none.
func (r *renderer) headingsAbove(node *extast.Table) float64 {
	total := 0.0
	for prev := node.PreviousSibling(); prev != nil; prev = prev.PreviousSibling() {
		heading, ok := prev.(*ast.Heading)
		if !ok {
			break
		}
		total += r.headingOwnHeight(heading)
	}
	if total > 0 {
		total += tableGap
	}
	return total
}

// minColumnWidth is the width below which no column is shrunk.
const minColumnWidth = 12.0

// raiseMinimumsForWords returns the column minimums raised so that the longest
// word of each column, e.g. an identifier, stays on one line. wordWidths holds
// the column width each longest word needs. A word that needs more than an equal
// share of availWidth would starve the other columns, so for such a column the
// longest part between two break opportunities (partWidths) is used instead.
// Columns that need the smallest increase go first, and the minimums never add
// up to more than availWidth because of the raise.
func raiseMinimumsForWords(minWidths, wordWidths, partWidths []float64, availWidth float64) []float64 {
	raised := slices.Clone(minWidths)
	share := availWidth / float64(len(raised))
	const reserve = 0.01 // keeps rounding from pushing the sum over availWidth
	budget := availWidth - reserve
	for _, w := range raised {
		budget -= w
	}

	type increase struct {
		col   int
		extra float64
	}
	var increases []increase
	for col, current := range raised {
		want := wordWidths[col]
		if want > share {
			want = partWidths[col]
		}
		if want > current && want <= share {
			increases = append(increases, increase{col, want - current})
		}
	}
	sort.SliceStable(increases, func(a, b int) bool { return increases[a].extra < increases[b].extra })
	for _, inc := range increases {
		if inc.extra > budget {
			break
		}
		raised[inc.col] += inc.extra
		budget -= inc.extra
	}
	return raised
}

// fitTableColumnWidths distributes availWidth across the table's columns.
// Without any positive column weight it keeps the content-driven legacy
// behavior. With at least one positive weight, weighted columns share the
// width left after unweighted columns keep their natural content width, so a
// dominant column (e.g. a long client name) is not squeezed by surrounding
// short numeric columns whose content is already narrower than its heading.
func fitTableColumnWidths(naturalWidths, minWidths, columnWeights []float64, availWidth float64) []float64 {
	numCols := len(naturalWidths)
	if numCols == 0 {
		return nil
	}

	// Normalized minimums and content widths (natural at least its minimum).
	mins := make([]float64, numCols)
	naturals := make([]float64, numCols)
	for i := 0; i < numCols; i++ {
		m := minColumnWidth
		if i < len(minWidths) && minWidths[i] > m {
			m = minWidths[i]
		}
		mins[i] = m
		naturals[i] = m
		if i < len(naturalWidths) && naturalWidths[i] > naturals[i] {
			naturals[i] = naturalWidths[i]
		}
	}

	weightOf := func(i int) float64 {
		if i < len(columnWeights) && columnWeights[i] > 0 {
			return columnWeights[i]
		}
		return 0
	}

	unweightedWidth := 0.0
	weightSum := 0.0
	weightedWidth := 0.0
	for i := 0; i < numCols; i++ {
		if weightOf(i) > 0 {
			weightSum += weightOf(i)
			continue
		}
		unweightedWidth += naturals[i]
	}
	weightedWidth = availWidth - unweightedWidth

	// Collect the columns that receive weighted distribution and the shortest
	// width they can honestly hold (headers on one line).
	widths := make([]float64, numCols)
	open := make([]int, 0, numCols)
	weightedMinSum := 0.0
	for i := 0; i < numCols; i++ {
		if weightOf(i) == 0 {
			widths[i] = naturals[i]
			continue
		}
		widths[i] = -1
		open = append(open, i)
		weightedMinSum += mins[i]
	}

	if weightSum <= 0 || availWidth <= 0 || weightedWidth < weightedMinSum {
		ok := weightSum > 0 && availWidth > 0 &&
			drainUnweightedHeadroom(naturals, mins, columnWeights, widths, availWidth)
		if !ok {
			return fitTableColumnWidthsByContent(naturals, mins, availWidth)
		}
		weightedWidth = weightedMinSum
	}

	// Assign weighted columns proportional to their weights. Columns whose
	// share would fall below their minimum are pinned at the minimum and the
	// remaining columns re-share what is left.
	fixedWeighted := 0.0
	for range numCols + 1 {
		if len(open) == 0 {
			break
		}
		flexBudget := weightedWidth - fixedWeighted
		flexWeight := 0.0
		for _, i := range open {
			flexWeight += weightOf(i)
		}
		if flexWeight <= 0 || flexBudget <= 0 {
			// Nothing left to share: pin the rest to their minimums and let the
			// final overflow correction restore consistency.
			for _, i := range open {
				widths[i] = mins[i]
			}
			break
		}
		shifted := false
		var stillOpen []int
		for _, i := range open {
			widths[i] = flexBudget * weightOf(i) / flexWeight
			if widths[i] < mins[i] {
				widths[i] = mins[i]
				fixedWeighted += mins[i]
				shifted = true
				continue
			}
			stillOpen = append(stillOpen, i)
		}
		open = stillOpen
		if !shifted {
			break
		}
	}

	totalWidth := 0.0
	for _, w := range widths {
		totalWidth += w
	}
	if totalWidth > availWidth {
		// Degenerate configuration (minimums alone overflow): fall back to the
		// content-driven distribution rather than exceeding the page width.
		return fitTableColumnWidthsByContent(naturals, mins, availWidth)
	}

	delta := availWidth
	for _, w := range widths {
		delta -= w
	}
	widths[numCols-1] += delta
	return widths
}

// drainUnweightedHeadroom reports whether the shortfall a weighted column
// needs can be recovered by shrinking the unweighted columns from their
// natural widths toward their minimums. On success it adjusts widths in place
// and the weighted pool becomes the weighted minimum sum.
func drainUnweightedHeadroom(naturals, mins, columnWeights, widths []float64, availWidth float64) bool {
	weightedMinSum := 0.0
	for i := range naturals {
		weight := 0.0
		if i < len(columnWeights) && columnWeights[i] > 0 {
			weight = columnWeights[i]
		}
		if weight > 0 {
			weightedMinSum += mins[i]
		}
	}
	pool := availWidth
	for i := range naturals {
		weight := 0.0
		if i < len(columnWeights) && columnWeights[i] > 0 {
			weight = columnWeights[i]
		}
		if weight == 0 {
			pool -= naturals[i]
		}
	}
	deficit := weightedMinSum - pool
	extraSum := 0.0
	for i := range naturals {
		weight := 0.0
		if i < len(columnWeights) && columnWeights[i] > 0 {
			weight = columnWeights[i]
		}
		if weight == 0 && naturals[i] > mins[i] {
			extraSum += naturals[i] - mins[i]
		}
	}
	if deficit <= 0 || extraSum < deficit {
		return false
	}
	for i := range naturals {
		weight := 0.0
		if i < len(columnWeights) && columnWeights[i] > 0 {
			weight = columnWeights[i]
		}
		if weight == 0 {
			extra := naturals[i] - mins[i]
			if extra > 0 {
				widths[i] = naturals[i] - deficit*(extra/extraSum)
			} else {
				widths[i] = naturals[i]
			}
		}
	}
	return true
}

// fitTableColumnWidthsByContent sizes columns purely by content: natural
// widths fill the page only when they fit, otherwise the surplus above the
// minimum widths is distributed proportionally.
func fitTableColumnWidthsByContent(naturalWidths, minWidths []float64, availWidth float64) []float64 {
	numCols := len(naturalWidths)
	if numCols == 0 {
		return nil
	}

	widths := make([]float64, numCols)
	mins := make([]float64, numCols)
	sumNatural := 0.0
	sumMin := 0.0

	for i := 0; i < numCols; i++ {
		m := minColumnWidth
		if i < len(minWidths) && minWidths[i] > m {
			m = minWidths[i]
		}
		mins[i] = m
		sumMin += m

		w := m
		if i < len(naturalWidths) && naturalWidths[i] > w {
			w = naturalWidths[i]
		}
		widths[i] = w
		sumNatural += w
	}

	if availWidth <= 0 {
		return widths
	}
	if sumNatural <= availWidth {
		return widths
	}

	// If even minimum widths do not fit, scale minima proportionally.
	if sumMin >= availWidth {
		out := make([]float64, numCols)
		if sumMin == 0 {
			each := availWidth / float64(numCols)
			for i := range out {
				out[i] = each
			}
		} else {
			for i := range out {
				out[i] = availWidth * (mins[i] / sumMin)
			}
		}
		delta := availWidth
		for _, w := range out {
			delta -= w
		}
		out[numCols-1] += delta
		return out
	}

	remaining := availWidth - sumMin
	extras := make([]float64, numCols)
	sumExtra := 0.0
	for i := 0; i < numCols; i++ {
		extra := widths[i] - mins[i]
		if extra < 0 {
			extra = 0
		}
		extras[i] = extra
		sumExtra += extra
	}

	out := make([]float64, numCols)
	if sumExtra == 0 {
		eachExtra := remaining / float64(numCols)
		for i := range out {
			out[i] = mins[i] + eachExtra
		}
	} else {
		for i := range out {
			out[i] = mins[i] + remaining*(extras[i]/sumExtra)
		}
	}

	delta := availWidth
	for _, w := range out {
		delta -= w
	}
	out[numCols-1] += delta
	return out
}

func (r *renderer) wrapTableCellText(text string, maxWidth float64) []string {
	text = sanitizePDFText(text)
	if text == "" {
		return []string{""}
	}
	if maxWidth <= 0 {
		return []string{text}
	}

	text = strings.ReplaceAll(text, "\r\n", "\n")
	parts := strings.Split(text, "\n")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			out = append(out, "")
			continue
		}
		lines := r.pdf.SplitText(part, maxWidth)
		if len(lines) == 0 {
			out = append(out, "")
			continue
		}
		out = append(out, lines...)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func (r *renderer) emojiTextWidth(text string) float64 {
	width := 0.0
	emojiW := (r.tableLineHeight() - 0.5) + 0.5
	for _, seg := range splitTextSegments(text) {
		if len(seg.emojis) > 0 {
			width += emojiW
			continue
		}
		width += r.pdf.GetStringWidth(sanitizePDFText(seg.text))
	}
	return width
}

// textContainsEmoji reports whether s holds any emoji rune (including the
// start of a ZWJ / modifier sequence). It is used to guard fpdf calls that
// index a width table by rune up to U+FFFF (e.g. SplitText, GetStringWidth
// on raw text) so supplementary-plane emoji do not panic them.
func textContainsEmoji(s string) bool {
	for _, r := range s {
		if emoji.IsEmojiRune(r) {
			return true
		}
	}
	return false
}

// setCellSegFont selects a built-in font. It remains for existing callers;
// styled table rendering uses setCellSegmentFont below.
func (r *renderer) setCellSegFont(mono, isHeader bool) {
	r.setCellSegmentFont(cellSegment{mono: mono}, isHeader)
}

func (r *renderer) setCellSegmentFont(seg cellSegment, isHeader bool) {
	sized := func(size float64) float64 {
		if seg.scale == 0 {
			return size
		}
		return max(size*seg.scale, minTableFontSize)
	}
	if seg.mono {
		r.pdf.SetFont(monoFontFamily, "", sized(r.tableMonoFontSize()))
		return
	}
	family, ok := r.resolveFontFamily(seg.fontFamily)
	if !ok {
		family = defFontFamily
	}
	style := ""
	if isHeader {
		style = "B"
	}
	r.pdf.SetFont(family, style, sized(r.tableBodyFontSize()))
}

func (r *renderer) cellContentWidth(cell *tableCell, bold bool) float64 {
	var width float64
	for _, seg := range cell.segments {
		r.setCellSegmentFont(seg, bold)
		text := strings.ReplaceAll(seg.text, "\n", " ")
		if seg.mono {
			width += r.pdf.GetStringWidth(sanitizePDFText(text))
		} else {
			width += r.emojiTextWidth(text)
		}
	}
	return width
}

type cellToken struct {
	segment cellSegment
	isSpace bool
}

func tokenizeCellSegment(seg cellSegment) []cellToken {
	var tokens []cellToken
	for i := 0; i < len(seg.text); {
		j := i
		space := seg.text[i] == ' ' || seg.text[i] == '\t'
		for j < len(seg.text) && (seg.text[j] == ' ' || seg.text[j] == '\t') == space {
			j++
		}
		part := seg
		part.text = seg.text[i:j]
		tokens = append(tokens, cellToken{segment: part, isSpace: space})
		i = j
	}
	return tokens
}

func (r *renderer) cellTokenWidth(token cellToken, isHeader bool) float64 {
	r.setCellSegmentFont(token.segment, isHeader)
	if token.segment.mono {
		return r.pdf.GetStringWidth(sanitizePDFText(token.segment.text))
	}
	return r.emojiTextWidth(token.segment.text)
}

// longestWordWidths measures the widest word of a cell and its widest part
// between two break opportunities (see splitAtPunctuation).
func (r *renderer) longestWordWidths(cell *tableCell) (word, part float64) {
	for _, segment := range cell.segments {
		for _, text := range strings.Split(segment.text, "\n") {
			line := segment
			line.text = text
			for _, token := range tokenizeCellSegment(line) {
				if token.isSpace {
					continue
				}
				width := r.cellTokenWidth(token, cell.isHeader)
				word = max(word, width)
				if width <= part {
					continue
				}
				for _, piece := range splitAtPunctuation(token.segment.text) {
					token.segment.text = piece
					part = max(part, r.cellTokenWidth(token, cell.isHeader))
				}
			}
		}
	}
	return word, part
}

// softBreakChars are the characters after which a word that is wider than its
// column may be broken.
const softBreakChars = `_:/\.,;-=+&?@|()[]{}<>`

// splitAtPunctuation splits a word after punctuation that joins two parts of an
// identifier, path, URL or expression: "cv::INTER_AREA." becomes "cv::", "INTER_"
// and "AREA.". Punctuation stays with the text before it, at the start of the
// word it stays with the text after it, and decimal numbers are kept together.
func splitAtPunctuation(word string) []string {
	isText := func(ch rune) bool { return unicode.IsLetter(ch) || unicode.IsDigit(ch) || unicode.IsMark(ch) }
	runes := []rune(word)
	var parts []string
	start, hasText := 0, false
	for i, ch := range runes {
		if isText(ch) {
			hasText = true
			continue
		}
		if !hasText || i+1 == len(runes) || !isText(runes[i+1]) || !strings.ContainsRune(softBreakChars, ch) {
			continue
		}
		if (ch == '.' || ch == ',') && unicode.IsDigit(runes[i-1]) && unicode.IsDigit(runes[i+1]) {
			continue
		}
		parts = append(parts, string(runes[start:i+1]))
		start, hasText = i+1, false
	}
	return append(parts, string(runes[start:]))
}

// breakLongWord splits a word that is wider than maxWidth at punctuation, and
// between characters only where a single part is still too wide. Every character
// is kept. Other tokens are returned unchanged.
func (r *renderer) breakLongWord(token cellToken, isHeader bool, maxWidth float64) []cellToken {
	if token.isSpace || r.cellTokenWidth(token, isHeader) <= maxWidth {
		return []cellToken{token}
	}
	if !token.segment.mono && textContainsEmoji(token.segment.text) {
		return []cellToken{token}
	}
	var tokens []cellToken
	add := func(text string) {
		token.segment.text = text
		tokens = append(tokens, token)
	}
	r.setCellSegmentFont(token.segment, isHeader)
	for _, text := range splitAtPunctuation(sanitizePDFText(token.segment.text)) {
		if r.pdf.GetStringWidth(text) <= maxWidth {
			add(text)
			continue
		}
		start, width := 0, 0.0
		for i, ch := range text {
			chWidth := r.pdf.GetStringWidth(string(ch))
			if i > start && width+chWidth > maxWidth {
				add(text[start:i])
				start, width = i, 0
			}
			width += chWidth
		}
		add(text[start:])
	}
	return tokens
}

func (r *renderer) wrapCellSegments(cell *tableCell, maxWidth float64) [][]cellSegment {
	if len(cell.segments) == 0 {
		return [][]cellSegment{{}}
	}
	if maxWidth <= 0 {
		return [][]cellSegment{append([]cellSegment(nil), cell.segments...)}
	}
	var rows [][]cellSegment
	var current []cellSegment
	for _, segment := range cell.segments {
		for index, part := range strings.Split(segment.text, "\n") {
			if index > 0 {
				rows = append(rows, current)
				current = nil
			}
			if part != "" {
				segmentCopy := segment
				segmentCopy.text = part
				current = append(current, segmentCopy)
			}
		}
	}
	rows = append(rows, current)
	var lines [][]cellSegment
	for _, row := range rows {
		if len(row) == 0 {
			lines = append(lines, []cellSegment{{}})
			continue
		}
		lines = append(lines, r.wrapRowByWords(cell.isHeader, row, maxWidth)...)
	}
	if len(lines) == 0 {
		return [][]cellSegment{{}}
	}
	return lines
}

func (r *renderer) wrapRowByWords(isHeader bool, row []cellSegment, maxWidth float64) [][]cellSegment {
	var tokens []cellToken
	for _, segment := range row {
		for _, token := range tokenizeCellSegment(segment) {
			tokens = append(tokens, r.breakLongWord(token, isHeader, maxWidth)...)
		}
	}
	if len(tokens) == 0 {
		return [][]cellSegment{{}}
	}
	var lines [][]cellSegment
	var current []cellToken
	width := 0.0
	flush := func() {
		for len(current) > 0 && current[len(current)-1].isSpace {
			current = current[:len(current)-1]
		}
		var line []cellSegment
		for _, token := range current {
			segment := token.segment
			if n := len(line); n > 0 && sameCellStyle(line[n-1], segment) {
				line[n-1].text += segment.text
			} else {
				line = append(line, segment)
			}
		}
		if len(line) == 0 {
			line = []cellSegment{{}}
		}
		lines = append(lines, line)
		current = nil
		width = 0
	}
	for _, token := range tokens {
		if token.isSpace && len(current) == 0 {
			continue
		}
		tokenWidth := r.cellTokenWidth(token, isHeader)
		if width+tokenWidth > maxWidth && len(current) > 0 {
			flush()
			if token.isSpace {
				continue
			}
		}
		current = append(current, token)
		width += tokenWidth
	}
	if len(current) > 0 {
		flush()
	}
	if len(lines) == 0 {
		return [][]cellSegment{{}}
	}
	return lines
}

func (r *renderer) segDrawWidth(seg cellSegment, isHeader bool) float64 {
	r.setCellSegmentFont(seg, isHeader)
	if seg.mono {
		return r.pdf.GetStringWidth(sanitizePDFText(seg.text))
	}
	return r.emojiTextWidth(seg.text)
}

func (r *renderer) drawCellSegmentsLine(x, y, innerW float64, align string, isHeader bool, line []cellSegment) {
	ambientFamily, ambientStyle := r.pdf.GetFontFamily(), r.pdf.GetFontStyle()
	ambientSize, _ := r.pdf.GetFontSize()
	ambientR, ambientG, ambientB := r.pdf.GetTextColor()
	ambientFillR, ambientFillG, ambientFillB := r.pdf.GetFillColor()
	defer func() {
		r.pdf.SetFont(ambientFamily, ambientStyle, ambientSize)
		r.pdf.SetTextColor(ambientR, ambientG, ambientB)
		r.pdf.SetFillColor(ambientFillR, ambientFillG, ambientFillB)
	}()

	lineWidth := 0.0
	for _, seg := range line {
		lineWidth += r.segDrawWidth(seg, isHeader)
	}
	startX := x
	if align == "C" {
		startX = x + (innerW-lineWidth)/2
	} else if align == "R" {
		startX = x + innerW - lineWidth
	}
	if startX < x {
		startX = x
	}
	r.pdf.SetXY(startX, y)
	for _, seg := range line {
		width := r.segDrawWidth(seg, isHeader)
		if seg.color != nil {
			r.pdf.SetTextColor(seg.color[0], seg.color[1], seg.color[2])
		}
		if seg.background != nil {
			atX, atY := r.pdf.GetXY()
			r.pdf.SetFillColor(seg.background[0], seg.background[1], seg.background[2])
			r.pdf.Rect(atX, atY, width, r.tableLineHeight(), "F")
			r.pdf.SetXY(atX, atY)
		}
		if seg.mono {
			if text := sanitizePDFText(seg.text); text != "" {
				r.pdf.Write(r.tableLineHeight(), text)
			}
		} else {
			r.renderTextWithEmoji(seg.text)
		}
		// A segment's color/background must not become ambient table state.
		r.pdf.SetTextColor(ambientR, ambientG, ambientB)
		r.pdf.SetFillColor(ambientFillR, ambientFillG, ambientFillB)
	}
}
