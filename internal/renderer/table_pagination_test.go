package renderer

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

const testPageBottom = 297.0 - marginBottom

// textCell builds a plain cell. Newlines in s are line breaks, as <br> is.
func textCell(s string) tableCell {
	cell := tableCell{align: "L"}
	cell.appendText(s)
	return cell
}

func textRow(cells ...string) tableRow {
	var row tableRow
	for _, s := range cells {
		row.cells = append(row.cells, textCell(s))
	}
	return row
}

func headerRow(cells ...string) tableRow {
	row := textRow(cells...)
	for i := range row.cells {
		row.cells[i].isHeader = true
	}
	return row
}

// numberedLines returns n short lines: "prefix 1", "prefix 2", …
func numberedLines(prefix string, n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("%s %d", prefix, i+1)
	}
	return strings.Join(lines, "\n")
}

// renderTableRows draws a table that starts at startY and returns every line drawn.
func renderTableRows(t *testing.T, r *renderer, startY float64, rows ...tableRow) []placedTableLine {
	t.Helper()
	var placed []placedTableLine
	r.tableTrace = func(l placedTableLine) { placed = append(placed, l) }
	r.tableData = &tableData{rows: rows, alignMode: "L"}
	r.pdf.SetY(startY)
	r.renderTable()
	require.NoError(t, r.pdf.Error())
	return placed
}

// cellText joins the lines of one cell in drawing order.
func cellText(placed []placedTableLine, row, col int) string {
	var lines []string
	for _, l := range placed {
		if l.Row == row && l.Col == col {
			lines = append(lines, l.Text)
		}
	}
	return strings.Join(lines, "\n")
}

func requireTableWithinPage(t *testing.T, placed []placedTableLine, top float64) {
	t.Helper()
	for _, l := range placed {
		require.GreaterOrEqual(t, l.Y, top, "line %q starts above the content area", l.Text)
		require.LessOrEqual(t, l.Y+l.H, testPageBottom+1e-6, "line %q reaches into the bottom margin", l.Text)
	}
}

// requireNoOrphanHeader fails when a page ends with the header row (row 0).
func requireNoOrphanHeader(t *testing.T, placed []placedTableLine) {
	t.Helper()
	header, body := map[int]int{}, map[int]bool{}
	for _, l := range placed {
		if l.Row == 0 {
			if l.Col == 0 && l.Line == 0 {
				header[l.Page]++
			}
		} else {
			body[l.Page] = true
		}
	}
	for page, count := range header {
		require.True(t, body[page], "page %d shows the header without any row", page)
		require.Equal(t, 1, count, "page %d shows the header more than once", page)
	}
}

func TestRenderTable_SplitsRowTallerThanThePage(t *testing.T) {
	styles := map[string]TableStyle{
		"default":          {},
		"dense borderless": {FontSize: 8, Borderless: true},
	}
	for name, style := range styles {
		for _, lines := range []int{60, 200} { // two pages, and more than two
			t.Run(fmt.Sprintf("%s/%d lines", name, lines), func(t *testing.T) {
				r := newTableTestRenderer(t)
				r.tableStyle = style
				long, short := numberedLines("line", lines), numberedLines("short", 3)
				placed := renderTableRows(t, r, 60,
					headerRow("Criterio", "Puntaje", "Observaciones"),
					textRow(short, "", long),
					textRow("after", "1", "last row"))

				// Every line is drawn exactly once and in order.
				assert.Equal(t, long, cellText(placed, 1, 2))
				assert.Equal(t, short, cellText(placed, 1, 0), "a short cell is not repeated on the next page")
				assert.Equal(t, "last row", cellText(placed, 2, 2))
				requireTableWithinPage(t, placed, marginTop)
				requireNoOrphanHeader(t, placed)

				pages := r.pdf.PageCount()
				if lines == 60 {
					require.Equal(t, 2, pages)
				} else {
					require.Greater(t, pages, 2)
				}
				require.Len(t, r.tableData.repeatedHeaderPages, pages-1)
				for i, page := range r.tableData.repeatedHeaderPages {
					require.Equal(t, i+2, page)
				}
				assert.Equal(t, pages, placed[len(placed)-1].Page, "the table ends on the last page")
			})
		}
	}
}

func TestRenderTable_SplitRowStartsBelowExistingContent(t *testing.T) {
	long := numberedLines("line", 100)

	r := newTableTestRenderer(t)
	placed := renderTableRows(t, r, 100, headerRow("A"), textRow(long))
	assert.Equal(t, 1, placed[0].Page, "a row that has to be split anyway uses the rest of the page")

	// Only one or two lines would fit: start on the next page instead.
	r = newTableTestRenderer(t)
	placed = renderTableRows(t, r, testPageBottom-25, headerRow("A"), textRow(long))
	assert.Equal(t, 2, placed[0].Page)
	assert.Equal(t, long, cellText(placed, 1, 0))
}

func TestRenderTable_SplitsTallHeaderAndDoesNotRepeatIt(t *testing.T) {
	r := newTableTestRenderer(t)
	header := numberedLines("head", 70)
	placed := renderTableRows(t, r, marginTop, headerRow(header), textRow(numberedLines("line", 80)))

	assert.Equal(t, header, cellText(placed, 0, 0))
	assert.Equal(t, numberedLines("line", 80), cellText(placed, 1, 0))
	assert.Empty(t, r.tableData.repeatedHeaderPages)
	requireTableWithinPage(t, placed, marginTop)
}

func TestRenderTable_KeepsRowThatFitsOnOnePageWhole(t *testing.T) {
	r := newTableTestRenderer(t)
	placed := renderTableRows(t, r, 100,
		headerRow("A"), textRow("first"), textRow(numberedLines("line", 35)))
	for _, l := range placed {
		if l.Row == 2 {
			require.Equal(t, 2, l.Page, "a row that fits on one page must not be split")
		}
	}
}

func TestRenderTable_RowThatFillsThePageExactlyStays(t *testing.T) {
	const lines = 10
	height := lines*lineHeight + fontMM(fontSize) // text plus vertical padding
	start := testPageBottom - height - tableGap

	r := newTableTestRenderer(t)
	renderTableRows(t, r, start, textRow(numberedLines("line", lines)))
	assert.Equal(t, 1, r.pdf.PageCount())

	r = newTableTestRenderer(t)
	placed := renderTableRows(t, r, start+0.1, textRow(numberedLines("line", lines)))
	assert.Equal(t, 2, r.pdf.PageCount())
	assert.Equal(t, 2, placed[0].Page)
}

func TestRenderTable_DoesNotLeaveABlankPage(t *testing.T) {
	r := newTableTestRenderer(t)
	r.tableStyle.FontSize = 8
	// The row fits on an empty page only without the gap above the table.
	room := testPageBottom - marginTop - fontMM(fontSize)
	lines := int(room / r.tableLineHeight())
	require.Less(t, room-float64(lines)*r.tableLineHeight(), tableGap)

	placed := renderTableRows(t, r, marginTop, textRow(numberedLines("line", lines)))
	assert.Equal(t, 1, placed[0].Page)
	assert.Equal(t, 1, r.pdf.PageCount())
	requireTableWithinPage(t, placed, marginTop)
}

func TestRenderTable_NeverLeavesHeaderAlone(t *testing.T) {
	for name, body := range map[string]string{
		"one line":        "row",
		"several lines":   numberedLines("line", 12),
		"almost a page":   numberedLines("line", 38),
		"more than one":   numberedLines("line", 90),
		"one empty cell ": "",
	} {
		t.Run(name, func(t *testing.T) {
			moved := false
			for startY := 60.0; startY <= testPageBottom; startY += 4 {
				r := newTableTestRenderer(t)
				placed := renderTableRows(t, r, startY, headerRow("Criterio", "Notas"), textRow("x", body), textRow("y", "z"))
				requireNoOrphanHeader(t, placed)
				requireTableWithinPage(t, placed, marginTop)
				if placed[0].Page == 2 {
					moved = true
					require.NotContains(t, r.tableData.repeatedHeaderPages, 2, "the header moved, it was not repeated")
				}
			}
			require.True(t, moved, "some start position must move the header to the next page")
		})
	}
}

func TestRender_TallRowBelowCompanyHeader(t *testing.T) {
	md := "| A | B |\n|---|---|\n| x | " + strings.ReplaceAll(numberedLines("line", 150), "\n", "<br>") + " |\n"
	var placed []placedTableLine
	var out bytes.Buffer
	require.NoError(t, Render([]byte(md), &out, Options{
		Header:      Header{Title: "Synthetic"},
		PageNumbers: true,
		tableTrace:  func(l placedTableLine) { placed = append(placed, l) },
	}))
	assert.Equal(t, numberedLines("line", 150), cellText(placed, 1, 1))
	requireTableWithinPage(t, placed, marginTop+16)
	assert.Equal(t, placed[len(placed)-1].Page, countPDFPages(out.Bytes()))
}

// A table that moves to the next page takes the headings directly above along.
func TestRender_HeadingStaysWithTable(t *testing.T) {
	for name, lines := range map[string]int{"short row": 1, "tall row": 25, "row of almost a page": 38, "row taller than a page": 70} {
		t.Run(name, func(t *testing.T) {
			row := strings.ReplaceAll(numberedLines("line", lines), "\n", "<br>")
			for _, paragraphs := range []int{0, 1, 8, 15, 16, 17, 18, 19, 20} {
				md := strings.Repeat("Text.\n\n", paragraphs) + "## Section\n\n### Table\n\n| A | B |\n|---|---|\n| x | " + row + " |\n"
				var placed []placedTableLine
				var headings []placedHeading
				require.NoError(t, Render([]byte(md), &bytes.Buffer{}, Options{
					tableTrace:   func(l placedTableLine) { placed = append(placed, l) },
					headingTrace: func(h placedHeading) { headings = append(headings, h) },
				}))
				require.Len(t, headings, 2)
				for _, h := range headings {
					require.Equal(t, placed[0].Page, h.Page, "heading and table are apart after %d paragraphs", paragraphs)
				}
				requireNoOrphanHeader(t, placed)
				requireTableWithinPage(t, placed, marginTop)
			}
		})
	}
}

// --- long words --------------------------------------------------------------

func TestSplitAtPunctuation(t *testing.T) {
	for word, want := range map[string][]string{
		"palabra":                    {"palabra"},
		"cv::INTER_LINEAR.":          {"cv::", "INTER_", "LINEAR."},
		"`estado.anterior`":          {"`estado.", "anterior`"},
		"ver(contar_rojos(ruta,":     {"ver(", "contar_", "rojos(", "ruta,"},
		"https://example.org/a-b?c=": {"https://", "example.", "org/", "a-", "b?", "c="},
		"--base-score":               {"--base-", "score"},
		"_privado":                   {"_privado"},
		"3.14159":                    {"3.14159"},
		"1,234.50":                   {"1,234.50"},
		"":                           {""},
	} {
		got := splitAtPunctuation(word)
		assert.Equal(t, want, got, "word %q", word)
		assert.Equal(t, word, strings.Join(got, ""), "no character may be lost")
	}
}

func lineTexts(lines [][]cellSegment) []string {
	var out []string
	for _, line := range lines {
		var b strings.Builder
		for _, seg := range line {
			b.WriteString(seg.text)
		}
		out = append(out, b.String())
	}
	return out
}

func TestWrapCellSegments_BreaksLongWordsAtPunctuationFirst(t *testing.T) {
	r := newTableTestRenderer(t)
	cell := textCell("usar cv::INTER_LINEAR.")
	full := r.cellTokenWidth(cellToken{segment: cellSegment{text: "cv::INTER_LINEAR."}}, false)

	assert.Equal(t, []string{"usar", "cv::INTER_LINEAR."}, lineTexts(r.wrapCellSegments(&cell, full+0.1)),
		"a word that fits on a line stays whole")
	assert.Equal(t, []string{"usar cv::", "INTER_", "LINEAR."}, lineTexts(r.wrapCellSegments(&cell, full*0.6)))
}

func TestWrapCellSegments_SplitsCharactersOnlyAsLastResort(t *testing.T) {
	r := newTableTestRenderer(t)
	for _, word := range []string{strings.Repeat("abcdefghij", 12), strings.Repeat("漢字", 30)} {
		for _, width := range []float64{1, 9, 25} {
			for _, mono := range []bool{false, true} {
				cell := tableCell{align: "L", segments: []cellSegment{{text: word, mono: mono}}}
				lines := r.wrapCellSegments(&cell, width)
				require.Greater(t, len(lines), 1)
				require.Equal(t, word, strings.Join(lineTexts(lines), ""), "no character may be lost")
				for _, line := range lines {
					if len([]rune(line[0].text)) > 1 {
						require.LessOrEqual(t, r.segDrawWidth(line[0], false), width+1e-6)
					}
				}
			}
		}
	}
}

func TestRaiseMinimumsForWords(t *testing.T) {
	const avail = 150.0 // an equal share of three columns is 50
	for _, tc := range []struct {
		name              string
		mins, word, parts []float64
		want              []float64
	}{
		{"word fits its share", []float64{20, 18, 25}, []float64{40, 10, 30}, []float64{15, 10, 20}, []float64{40, 18, 30}},
		{"word over its share uses its longest part", []float64{20, 18, 25}, []float64{90, 10, 10}, []float64{35, 10, 10}, []float64{35, 18, 25}},
		{"part over its share changes nothing", []float64{20, 18, 25}, []float64{90, 10, 10}, []float64{80, 10, 10}, []float64{20, 18, 25}},
		{"smallest increase first when room is short", []float64{20, 100, 20}, []float64{28, 10, 24}, []float64{28, 10, 24}, []float64{20, 100, 24}},
		{"no room left", []float64{60, 60, 60}, []float64{50, 50, 50}, []float64{50, 50, 50}, []float64{60, 60, 60}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := raiseMinimumsForWords(tc.mins, tc.word, tc.parts, avail)
			require.InDeltaSlice(t, tc.want, got, 1e-9)
		})
	}
}

func TestRenderTable_NarrowColumnKeepsIdentifiersWhole(t *testing.T) {
	for name, weights := range map[string][]float64{"by content": nil, "weighted": {1, 0, 9}} {
		t.Run(name, func(t *testing.T) {
			r := newTableTestRenderer(t)
			r.tableStyle.ColumnWeights = weights
			placed := renderTableRows(t, r, marginTop,
				headerRow("Criterio", "Puntaje", "Observaciones"),
				textRow("Ampliar `despues` con cv::INTER_LINEAR. Usar `estado.anterior` al inicio", "5 / 5", strings.Repeat("texto largo ", 150)))
			var lines []string
			for _, l := range placed {
				if l.Row == 1 && l.Col == 0 {
					lines = append(lines, l.Text)
				}
			}
			joined := strings.Join(lines, "\n")
			assert.Contains(t, joined, "cv::INTER_LINEAR.")
			assert.Contains(t, joined, "`estado.anterior`")
			assert.Greater(t, len(lines), 2, "the column is still narrow")
		})
	}
}

// --- <sub> and <sup> in cells ------------------------------------------------

// parseTable buffers the first table of md as the renderer does, without drawing it.
func parseTable(t *testing.T, md string) (*renderer, *tableData) {
	t.Helper()
	r := newTableTestRenderer(t)
	r.src = []byte(md)
	doc := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(r.src))
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		table, ok := n.(*extast.Table)
		if !ok {
			continue
		}
		r.handleTableEnter(table)
		for child := table.FirstChild(); child != nil; child = child.NextSibling() {
			require.NoError(t, ast.Walk(child, r.walk))
		}
		return r, r.tableData
	}
	t.Fatal("no table in the Markdown")
	return nil, nil
}

func TestTableCell_SubAndSupReduceFontSize(t *testing.T) {
	r, data := parseTable(t, "| A | B |\n|---|---|\n| **Nombre**<br><sub>pequeña `code` <sup>más</sup></sub> fin | <sup>abierta |\n| siguiente | x |\n")

	sizes := map[string]float64{}
	for _, row := range data.rows {
		for _, cell := range row.cells {
			for _, seg := range cell.segments {
				r.setCellSegmentFont(seg, false)
				size, _ := r.pdf.GetFontSize()
				sizes[strings.TrimSpace(seg.text)] = size
			}
		}
	}
	assert.InDelta(t, tableBodySize, sizes["Nombre"], 1e-9)
	assert.InDelta(t, tableBodySize*0.75, sizes["pequeña"], 1e-9)
	assert.InDelta(t, tableMonoSize*0.75, sizes["code"], 1e-9)
	assert.InDelta(t, tableBodySize*0.75*0.75, sizes["más"], 1e-9)
	assert.InDelta(t, tableBodySize, sizes["fin"], 1e-9)
	assert.InDelta(t, tableBodySize*0.75, sizes["abierta"], 1e-9)
	assert.InDelta(t, tableBodySize, sizes["siguiente"], 1e-9, "a tag left open ends with its cell")
	assert.Empty(t, r.savedFontSizes, "cells must not touch the font sizes of the text around the table")

	// Reduced text is also measured at its reduced size.
	normal, small := textCell("descripción"), textCell("descripción")
	small.segments[0].scale = 0.75
	assert.InDelta(t, r.cellContentWidth(&normal, false)*0.75, r.cellContentWidth(&small, false), 0.01)
}

func TestTableCell_ReducedTextHasAMinimumSize(t *testing.T) {
	r := newTableTestRenderer(t)
	r.tableStyle.FontSize = 5
	r.setCellSegmentFont(cellSegment{text: "x", scale: 0.75}, false)
	size, _ := r.pdf.GetFontSize()
	assert.InDelta(t, minTableFontSize, size, 1e-9)
}

// --- closing line ------------------------------------------------------------

func TestRender_ClosingLineIsNotAloneOnAPage(t *testing.T) {
	const closing = "\n---\n\n_Generated on 2026-01-01 with `some-tool`._\n"
	tableRows := func(n int) string {
		return "| A |\n|---|\n" + strings.Repeat("| x |\n", n)
	}
	blocks := map[string]func(n int) string{
		"table":      tableRows,
		"paragraphs": func(n int) string { return strings.Repeat("Text.\n\n", n) },
		"list":       func(n int) string { return strings.Repeat("- item\n", n) },
		"code":       func(n int) string { return "```\n" + strings.Repeat("x\n", n) + "```\n" },
	}
	for name, block := range blocks {
		for _, pageNumbers := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/page numbers %v", name, pageNumbers), func(t *testing.T) {
				pages := func(md string) int {
					var out bytes.Buffer
					require.NoError(t, Render([]byte(md), &out, Options{PageNumbers: pageNumbers}))
					return countPDFPages(out.Bytes())
				}
				// Largest block that fits on one page: the closing line does
				// not fit below it, nor below slightly smaller ones.
				full := 1 + sort.Search(60, func(i int) bool { return pages(block(i+2)) > 1 })
				require.Less(t, full, 60, "the test must reach the end of the page")
				for n := full - 3; n <= full+1; n++ {
					require.Equal(t, pages(block(n)), pages(block(n)+closing), "the closing line got its own page after %d lines", n)
				}
			})
		}
	}
}

func TestIsClosingLine(t *testing.T) {
	for _, tc := range []struct {
		name, ending string
		want         bool
	}{
		{"one line", "_Generated on 2026-01-01 with `some-tool`._", true},
		{"more text follows", "Short.\n\nAnother paragraph.", false},
		{"wraps", strings.Repeat("many words ", 30), false},
		{"source line break", "One\ntwo", false},
		{"hard line break", "One\\\ntwo", false},
		{"html break", "One<br>two", false},
		{"not a paragraph", "- item", false},
		{"nothing follows", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTableTestRenderer(t)
			r.src = []byte("Text.\n\n---\n\n" + tc.ending + "\n")
			doc := goldmark.New().Parser().Parse(text.NewReader(r.src))
			rule := doc.FirstChild().NextSibling()
			require.Equal(t, ast.KindThematicBreak, rule.Kind())
			assert.Equal(t, tc.want, r.isClosingLine(rule.NextSibling()))
		})
	}
}
