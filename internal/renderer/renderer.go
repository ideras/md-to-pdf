// Package renderer implements Markdown-to-PDF rendering.
package renderer

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"

	"codeberg.org/go-pdf/fpdf"
	"github.com/alecthomas/chroma/v2"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"

	"github.com/ideras/md-to-pdf/internal/emoji"
	"github.com/ideras/md-to-pdf/internal/fonts"
)

const (
	marginLeft     = 20.0
	marginRight    = 20.0
	marginTop      = 20.0
	marginBottom   = 20.0
	fontSize       = 11.0
	defFontFamily  = "DejaVu"
	monoFontFamily = "JetBrainsMono"

	// Table cell font sizes. Table body text and inline code are rendered
	// one and two steps below the page body font respectively, so dense
	// tables stay compact and inline code reads as smaller fixed-width text.
	tableBodySize = fontSize - 2 // 9 pt — body text inside table cells
	tableMonoSize = fontSize - 3 // 8 pt — inline code (monospace) inside table cells

	// minTableFontSize is the smallest size used for reduced text in a table.
	minTableFontSize = 4.0

	// scriptFontScale is the font-size factor applied by each <sub> or <sup>.
	scriptFontScale = 0.75
)

var lineHeight = fontMM(fontSize) * 1.6

func fontMM(pt float64) float64 {
	return pt * 25.4 / 72.0
}

// FontRole is the renderer-owned, immutable font representation.
type FontRole struct {
	Name       string
	Regular    []byte
	Bold       []byte
	Italic     []byte
	BoldItalic []byte
}

// TableStyle configures the appearance of Markdown tables for a single
// renderer invocation. Its zero value preserves the default table appearance.
type TableStyle struct {
	FontSize      float64
	Borderless    bool
	ColumnWeights []float64
}

// Header configures a title and optional PNG logo above the document body.
type Header struct {
	Title   string
	LogoPNG []byte
}

// Warning describes content that could not be rendered faithfully. Warnings
// identify where the problem is but never quote the document's text.
type Warning struct {
	Code     string
	Location string
	Message  string
}

// WarningUnsupportedCharacters is the Code of a warning about characters the
// PDF fonts cannot draw.
const WarningUnsupportedCharacters = "unsupported-characters"

// Options configure a single renderer invocation.
type Options struct {
	Fonts      []FontRole
	TableStyle TableStyle
	Header     Header

	// PageNumbers prints "Page N of M" inside the bottom margin of every page.
	PageNumbers bool
	// SourceLineOffset is the number of source lines removed before src, so
	// warnings report line numbers in the original document.
	SourceLineOffset int
	// Warn receives warnings in document order. It may be nil.
	Warn func(Warning)

	// codeTrace, when set, receives the geometry of every drawn code line.
	codeTrace func(placedCodeLine)
	// headingTrace, when set, receives the final position of every heading.
	headingTrace func(placedHeading)
	// tableTrace, when set, receives the position of every drawn table line.
	tableTrace func(placedTableLine)
}

// placedHeading records where a heading starts, for layout tests.
type placedHeading struct {
	Level int
	Page  int
	Y     float64
}

// Render converts Markdown source to PDF and writes it to w.
func Render(src []byte, w io.Writer, options Options) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("render markdown panic: %v", rec)
		}
	}()

	md := goldmark.New(goldmark.WithExtensions(extension.Table))
	reader := text.NewReader(src)
	doc := md.Parser().Parse(reader)
	pdf := fpdf.New("P", "mm", "A4", "")

	roles := []struct {
		logical string
		family  string
		role    FontRole
	}{
		{"default", defFontFamily, FontRole{"default", fonts.Regular, fonts.Bold, fonts.Italic, fonts.BoldItalic}},
		{"mono", monoFontFamily, FontRole{"mono", fonts.Mono, fonts.MonoBold, nil, nil}},
	}
	fontFamilies := map[string]string{"default": defFontFamily, "mono": monoFontFamily}
	for _, role := range options.Fonts {
		roles = append(roles, struct {
			logical string
			family  string
			role    FontRole
		}{role.Name, "md2pdf-" + role.Name, role})
		fontFamilies[role.Name] = "md2pdf-" + role.Name
	}
	for _, registered := range roles {
		regular := registered.role.Regular
		bold := registered.role.Bold
		italic := registered.role.Italic
		boldItalic := registered.role.BoldItalic
		if len(bold) == 0 {
			bold = regular
		}
		if len(italic) == 0 {
			italic = regular
		}
		if len(boldItalic) == 0 {
			boldItalic = regular
		}
		pdf.AddUTF8FontFromBytes(registered.family, "", regular)
		pdf.AddUTF8FontFromBytes(registered.family, "B", bold)
		pdf.AddUTF8FontFromBytes(registered.family, "I", italic)
		pdf.AddUTF8FontFromBytes(registered.family, "BI", boldItalic)
	}
	pdf.SetFont(defFontFamily, "", fontSize)
	pdf.SetMargins(marginLeft, marginTop, marginRight)
	pdf.SetAutoPageBreak(true, marginBottom)

	r := &renderer{
		pdf:             pdf,
		src:             src,
		width:           210 - marginLeft - marginRight, // A4 width minus margins
		registeredEmoji: make(map[string]bool),
		fontFamilies:    fontFamilies,
		currentStyle:    inlineStyle{fontFamily: "default"},
		tableStyle:      options.TableStyle,
		header:          options.Header,
		lineOffset:      options.SourceLineOffset,
		warnFn:          options.Warn,
		codeTrace:       options.codeTrace,
		headingTrace:    options.headingTrace,
		tableTrace:      options.tableTrace,
	}
	if options.PageNumbers {
		// The footer sits inside the bottom margin, below the auto page-break
		// trigger, so body text can never overlap the page number.
		pdf.AliasNbPages(pageCountAlias)
		pdf.SetFooterFunc(r.drawPageFooter)
	}
	// Repeat the company header on every page. homeMode stays false so fpdf
	// keeps the cursor where the header left it (just below the divider)
	// instead of resetting it over the drawn header.
	pdf.SetHeaderFuncMode(r.drawCompanyHeader, false)
	pdf.AddPage()
	pdf.SetFont(defFontFamily, "", fontSize)

	if err := ast.Walk(doc, r.walk); err != nil {
		return fmt.Errorf("render markdown: %w", err)
	}
	return pdf.Output(w)
}

// --- renderer ---

type renderer struct {
	pdf       *fpdf.Fpdf
	src       []byte
	width     float64
	listIdx   int
	listStack []listState

	// Table state
	inTable    bool
	tableData  *tableData
	curRow     *tableRow
	curCell    *tableCell
	tableStyle TableStyle
	header     Header

	// Saved left margin — restored when the outermost list ends
	// so wrapped list text aligns after the bullet, not at the page edge.
	savedLeftMargin float64

	// registeredEmoji tracks emoji sequences already registered as PNG images
	// in this fpdf instance. Keyed by EmojiSequenceKey (e.g. "1f469-200d-1f393").
	registeredEmoji map[string]bool

	// savedFontSizes is a stack used by <sub>/<sup> handling to restore the
	// font size when the closing tag is encountered.
	savedFontSizes []float64

	fontFamilies    map[string]string
	currentStyle    inlineStyle
	savedSpanStyles []inlineStyle

	// Blockquote rendering state.
	// blockquoteDepth counts nesting levels (0 = not inside a blockquote).
	// blockquoteStartY / blockquoteStartPage record where the current
	// blockquote began so we can draw the left accent bar at exit.
	blockquoteDepth     int
	blockquoteStartY    float64
	blockquoteStartPage int

	// Diagnostics.
	lineOffset     int
	warnFn         func(Warning)
	codeTrace      func(placedCodeLine)
	headingTrace   func(placedHeading)
	tableTrace     func(placedTableLine)
	codeBlockCount int
}

type listState struct {
	ordered bool
	idx     int
}

// drawCompanyHeader renders the company title and logo at the top of the
// current page. fpdf invokes it on every page via SetHeaderFuncMode; on page
// starts the cursor sits at the top margin.
func (r *renderer) drawCompanyHeader() {
	if r.header.Title == "" && len(r.header.LogoPNG) == 0 {
		return
	}

	y := marginTop
	titleX := marginLeft
	if len(r.header.LogoPNG) > 0 {
		const logoWidth = 20.0
		r.pdf.RegisterImageOptionsReader("md2pdf-header-logo", fpdf.ImageOptions{ImageType: "PNG"}, bytes.NewReader(r.header.LogoPNG))
		r.pdf.ImageOptions("md2pdf-header-logo", marginLeft, y, logoWidth, 0, false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "")
		titleX += logoWidth + 4
	}
	if r.header.Title != "" {
		r.pdf.SetFont(defFontFamily, "B", 16)
		r.pdf.SetTextColor(20, 75, 58)
		r.pdf.SetXY(titleX, y+7)
		r.pdf.CellFormat(marginLeft+r.width-titleX, 8, r.header.Title, "", 0, "L", false, 0, "")
	}

	lineY := y + r.companyHeaderHeight()
	r.pdf.SetDrawColor(20, 75, 58)
	r.pdf.SetLineWidth(0.4)
	r.pdf.Line(marginLeft, lineY, marginLeft+r.width, lineY)
	r.pdf.SetDrawColor(0, 0, 0)
	r.pdf.SetLineWidth(0.2)
	r.pdf.SetTextColor(0, 0, 0)
	r.pdf.SetFont(defFontFamily, "", fontSize)
	r.pdf.SetXY(marginLeft, r.pageContentTop())
}

// companyHeaderHeight is the distance from the top margin to the line that
// closes the company header, or 0 without a header.
func (r *renderer) companyHeaderHeight() float64 {
	switch {
	case len(r.header.LogoPNG) > 0:
		return 24
	case r.header.Title != "":
		return 12
	}
	return 0
}

// pageContentTop is where the content of a new page starts.
func (r *renderer) pageContentTop() float64 {
	if height := r.companyHeaderHeight(); height > 0 {
		return marginTop + height + 4
	}
	return marginTop
}

func (r *renderer) tableBodyFontSize() float64 {
	if r.tableStyle.FontSize >= 5 && r.tableStyle.FontSize <= fontSize {
		return r.tableStyle.FontSize
	}
	return tableBodySize
}

func (r *renderer) tableMonoFontSize() float64 {
	size := r.tableBodyFontSize() - 1
	if size < minTableFontSize {
		return minTableFontSize
	}
	return size
}

func (r *renderer) tableLineHeight() float64 {
	if r.tableStyle.FontSize >= 5 && r.tableStyle.FontSize <= fontSize {
		return fontMM(r.tableBodyFontSize()) * 1.6
	}
	return lineHeight
}

func (r *renderer) walk(n ast.Node, entering bool) (ast.WalkStatus, error) {
	switch node := n.(type) {
	case *ast.Heading:
		r.handleHeading(node, entering)
	case *ast.Paragraph:
		r.handleParagraph(entering)
	case *ast.Text:
		if entering {
			r.handleText(node)
		}
	case *ast.Emphasis:
		r.handleEmphasis(node, entering)
	case *ast.List:
		r.handleList(node, entering)
	case *ast.ListItem:
		r.handleListItem(node, entering)
	case *ast.FencedCodeBlock:
		if entering {
			r.handleFencedCodeBlock(node)
			return ast.WalkSkipChildren, nil
		}
	case *ast.CodeBlock:
		if entering {
			r.handleCodeBlock(node)
			return ast.WalkSkipChildren, nil
		}
	case *ast.CodeSpan:
		if entering {
			r.handleCodeSpan(node)
			return ast.WalkSkipChildren, nil
		}
	case *ast.RawHTML:
		if entering {
			r.handleRawHTML(node)
			return ast.WalkSkipChildren, nil
		}
	case *ast.ThematicBreak:
		if entering {
			r.handleThematicBreak(node)
		}
	case *ast.TextBlock:
		// TextBlock wraps inline content in tight list items.
		// Only add a line break when there is a following sibling
		// (e.g. a nested List after the paragraph text). Without this
		// check the Ln stacks with ListItem+List Leave Lns and creates
		// excessive gaps — 17mm instead of the natural 7-12mm.
		if !entering && n.NextSibling() != nil {
			r.pdf.Ln(lineHeight)
		}
	case *ast.Blockquote:
		r.handleBlockquote(node, entering)
	case *ast.Link:
		// Render link text; skip the URL
	case *ast.Document:
		// No-op

	// --- Table nodes ---
	case *extast.Table:
		if entering {
			r.handleTableEnter(node)
		} else {
			r.handleTableExit()
		}
	case *extast.TableHeader:
		// TableHeader cells are direct children (no TableRow wrapper in goldmark AST)
		// so we manually manage row lifecycle here
		if entering {
			r.handleTableRowEnter()
		} else {
			r.handleTableRowExit()
		}
	case *extast.TableRow:
		if entering {
			r.handleTableRowEnter()
		} else {
			r.handleTableRowExit()
		}
	case *extast.TableCell:
		if entering {
			r.handleTableCellEnter(node)
		} else {
			r.handleTableCellExit()
		}

	default:
		// Unknown node type — skip
	}
	return ast.WalkContinue, nil
}

// --- block handlers ---

// headingContainsEmoji returns true if the heading's text contains any
// emoji rune.  Used to decide whether to reserve extra space for the emoji
// image in the page-break guard.
func headingContainsEmoji(n *ast.Heading, src []byte) bool {
	for child := n.FirstChild(); child != nil; child = child.NextSibling() {
		if text, ok := child.(*ast.Text); ok {
			for _, r := range decodeMarkdownText(text.Segment.Value(src)) {
				if emoji.IsEmojiRune(r) {
					return true
				}
			}
		}
	}
	return false
}

func (r *renderer) handleHeading(node *ast.Heading, entering bool) {
	headingSize := 16.0 - float64(node.Level)*2
	if headingSize < fontSize {
		headingSize = fontSize
	}
	if !entering {
		// Use a line advance proportional to the heading font size so that
		// large headings have proper breathing room and their emoji images
		// (which are also sized to the font) never overflow into the next line.
		advance := fontMM(headingSize) * 1.45
		if advance < lineHeight {
			advance = lineHeight
		}
		r.pdf.Ln(advance)
		return
	}
	// Guard against page break between emoji image and heading text:
	// emoji images are placed with absolute coords (not flow), so the
	// PDF auto-page-break only sees the text after them.  If a heading
	// with emoji is near the page bottom, start it fresh on the next page.
	need := fontMM(headingSize) * 2.5 // text line + spacing
	if headingContainsEmoji(node, r.src) {
		need += 4.5 // space for the emoji image
	}
	// Keep the heading with the beginning of its content.
	need = math.Max(need, r.headingKeepHeight(node))
	_, brkMargin := r.pdf.GetAutoPageBreak()
	_, pageH := r.pdf.GetPageSize()
	if r.pdf.GetY()+need > pageH-brkMargin {
		r.pdf.AddPage()
	}
	if y := r.pdf.GetY(); y > marginTop+0.5 {
		r.pdf.Ln(fontMM(headingSize) * 0.5)
	}
	if r.headingTrace != nil {
		r.headingTrace(placedHeading{Level: node.Level, Page: r.pdf.PageNo(), Y: r.pdf.GetY()})
	}
	r.pdf.SetFont(defFontFamily, "B", headingSize)
}

// maxKeepWithNext caps the space reserved for keeping a heading with its
// content, so a heading near the page bottom moves to the next page only when a
// reasonable amount of its content would otherwise be left behind.
const maxKeepWithNext = 90.0

// headingKeepHeight estimates the vertical space needed to keep h on the same
// page as the start of the content that follows it: two lines of most blocks, or
// the first lines of a code block together with a short paragraph introducing
// it. Directly nested headings (a section heading followed by a sub-heading) are
// chained.
func (r *renderer) headingKeepHeight(h *ast.Heading) float64 {
	if height, ok := r.headingsWithTableHeight(h); ok {
		return height
	}
	total := r.headingOwnHeight(h)
	next := h.NextSibling()
	for ; next != nil && next.Kind() == ast.KindThematicBreak; next = next.NextSibling() {
		total += 8
	}
	switch b := next.(type) {
	case nil:
	case *ast.Heading:
		total += r.headingKeepHeight(b)
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		total += r.codeHeadHeight(b)
	case *ast.Paragraph:
		height := r.paragraphHeight(b)
		if intro := b.NextSibling(); height <= maxIntroLines*lineHeight && isCodeBlock(intro) {
			total += height + r.codeHeadHeight(intro)
		} else {
			total += math.Min(height, 2*lineHeight)
		}
	default:
		total += 2 * lineHeight
	}
	return math.Min(total, maxKeepWithNext)
}

// headingsWithTableHeight returns the space needed by h, the headings directly
// nested below it and the start of the table that follows them. ok is false when
// no table follows. The result is not limited to maxKeepWithNext: a table moves
// to the next page when its first rows do not fit, and the heading goes with it.
func (r *renderer) headingsWithTableHeight(h *ast.Heading) (height float64, ok bool) {
	for {
		height += r.headingOwnHeight(h)
		switch next := h.NextSibling().(type) {
		case *ast.Heading:
			h = next
		case *extast.Table:
			return height + r.tableStartHeight(next), true
		default:
			return 0, false
		}
	}
}

// maxIntroLines is the longest paragraph, including the space after it, that
// counts as the introduction of the code block that follows.
const maxIntroLines = 5

func isCodeBlock(n ast.Node) bool {
	return n != nil && (n.Kind() == ast.KindFencedCodeBlock || n.Kind() == ast.KindCodeBlock)
}

func (r *renderer) headingOwnHeight(h *ast.Heading) float64 {
	size := 16.0 - float64(h.Level)*2
	if size < fontSize {
		size = fontSize
	}
	own := fontMM(size) * 2.5
	if headingContainsEmoji(h, r.src) {
		own += 4.5
	}
	return own
}

// paragraphHeight estimates a paragraph's height from its explicit line breaks.
func (r *renderer) paragraphHeight(p *ast.Paragraph) float64 {
	lines := 1
	_ = ast.Walk(p, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := n.(*ast.Text); ok && entering && (t.HardLineBreak() || t.SoftLineBreak()) {
			lines++
		}
		return ast.WalkContinue, nil
	})
	return float64(lines+1) * lineHeight
}

// codeHeadHeight is the space needed for the first lines of a code block. An
// empty block draws no box and needs none.
func (r *renderer) codeHeadHeight(n ast.Node) float64 {
	text := r.collectCodeText(n)
	if text == "" {
		return 0
	}
	lines := strings.Count(text, "\n") + 1
	if lines > 3 {
		lines = 3
	}
	return 4 + float64(lines)*lineHeight
}

func (r *renderer) handleParagraph(entering bool) {
	if entering {
		// Inside a blockquote use italic to visually distinguish the quoted text.
		if r.blockquoteDepth > 0 {
			r.pdf.SetFont(defFontFamily, "I", fontSize)
		} else {
			r.pdf.SetFont(defFontFamily, "", fontSize)
		}
	} else {
		r.pdf.Ln(lineHeight)
	}
}

func (r *renderer) handleBlockquote(node *ast.Blockquote, entering bool) {
	const (
		bqIndent = 6.0 // mm indent per nesting level
		barWidth = 2.5 // mm — left accent bar thickness
	)

	if entering {
		// A little vertical breathing room before the block.
		r.pdf.Ln(2)
		r.blockquoteDepth++
		r.blockquoteStartY = r.pdf.GetY()
		r.blockquoteStartPage = r.pdf.PageNo()

		// Indent all text (including wrapped lines) by setting lMargin.
		newLeft := marginLeft + float64(r.blockquoteDepth)*bqIndent
		r.pdf.SetLeftMargin(newLeft)
		r.pdf.SetX(newLeft)
	} else {
		endY := r.pdf.GetY()

		// --- draw left accent bar ---
		// If the blockquote crossed a page break start the bar at the top
		// margin of the current page (not at the original Y on the old page).
		startY := r.blockquoteStartY
		if r.pdf.PageNo() != r.blockquoteStartPage {
			startY = marginTop
		}
		barX := marginLeft + float64(r.blockquoteDepth-1)*bqIndent + barWidth/2 + 0.5
		r.pdf.SetDrawColor(108, 117, 125) // slate-gray accent
		r.pdf.SetLineWidth(barWidth)
		r.pdf.Line(barX, startY, barX, endY)
		r.pdf.SetDrawColor(0, 0, 0)
		r.pdf.SetLineWidth(0.2)

		// --- restore margins ---
		r.blockquoteDepth--
		if r.blockquoteDepth > 0 {
			r.pdf.SetLeftMargin(marginLeft + float64(r.blockquoteDepth)*bqIndent)
		} else {
			r.pdf.SetLeftMargin(marginLeft)
		}
		r.pdf.Ln(2)
	}
}

// --- inline handlers ---

func (r *renderer) handleText(node *ast.Text) {
	raw := r.textOf(node)
	// Don't skip empty nodes: a hard line break (two trailing spaces in Markdown)
	// is represented as Text("") with HardLineBreak()==true.
	if raw == "" && !node.HardLineBreak() {
		return
	}
	// If inside a table cell, buffer the RAW text (not sanitised). Emoji
	// runes must survive buffering so the table renderer can draw them as
	// inline images later (drawCellSegmentsLine → renderTextWithEmoji).
	// Sanitising here would replace supplementary-plane emoji (e.g. 👍
	// U+1F44D) with '?', which is the bug where some emojis render as '?'
	// inside tables while BMP emojis (e.g. ✅ U+2705) render fine.
	// renderTextWithEmoji applies sanitizePDFText to plain-text portions only.
	if r.curCell != nil {
		if raw != "" {
			r.curCell.appendStyledText(raw, r.currentStyle)
		}
		switch {
		case node.HardLineBreak():
			r.curCell.appendStyledText("\n", r.currentStyle)
		case node.SoftLineBreak():
			r.curCell.appendStyledText("\n", r.currentStyle)
		}
		return
	}
	// Render text with inline emoji images for emoji runes.
	if raw != "" {
		r.applyInlineStyle()
		r.renderStyledText(raw)
	}
	switch {
	case node.HardLineBreak():
		// Two trailing spaces in Markdown → hard line break: advance to next line.
		r.pdf.Ln(lineHeight)
	case node.SoftLineBreak():
		// Soft line break: honor the source newline as a visible line break.
		r.pdf.Ln(lineHeight)
	}
}

// textOf returns the displayed text of a Markdown text node: backslash escapes
// and character references are resolved unless the node is raw.
func (r *renderer) textOf(node *ast.Text) string {
	value := node.Segment.Value(r.src)
	if node.IsRaw() {
		return string(value)
	}
	return decodeMarkdownText(value)
}

// renderStyledText writes a single inline run and, when it fits on the
// current line, paints its requested background before the text. Multi-line
// backgrounds are intentionally skipped rather than drawn incorrectly.
func (r *renderer) renderStyledText(text string) {
	if r.currentStyle.background == nil {
		r.renderTextWithEmoji(text)
		return
	}
	width := r.emojiTextWidth(text)
	x, y := r.pdf.GetXY()
	pageW, pageH := r.pdf.GetPageSize()
	_, _, right, bottom := r.pdf.GetMargins()
	if width <= 0 || x+width > pageW-right || y+lineHeight > pageH-bottom {
		r.renderTextWithEmoji(text)
		return
	}
	fillR, fillG, fillB := r.pdf.GetFillColor()
	bg := r.currentStyle.background
	r.pdf.SetFillColor(bg[0], bg[1], bg[2])
	r.pdf.Rect(x, y, width, lineHeight, "F")
	r.pdf.SetFillColor(fillR, fillG, fillB)
	r.pdf.SetXY(x, y)
	r.renderTextWithEmoji(text)
}

// sanitizePDFText replaces runes unsupported by go-pdf/fpdf UTF-8 writer.
// fpdf internally uses a width table indexed by rune value up to U+FFFF,
// so supplementary-plane code points (e.g. emoji) can panic with
// "index out of range [128xxx] with length 65536".
// ZWJ (U+200D) and variation selectors (U+FE0F/FE0E) are also stripped here
// as a safety net — they are handled upstream by renderEmojiSequence and
// must never reach pdf.Write.
func sanitizePDFText(s string) string {
	if s == "" {
		return s
	}

	needsSanitize := false
	for _, ch := range s {
		if ch > 0xFFFF || ch == 0 || ch == 0x200D || ch == 0xFE0F || ch == 0xFE0E {
			needsSanitize = true
			break
		}
	}
	if !needsSanitize {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for _, ch := range s {
		switch {
		case ch == 0, ch == 0x200D, ch == 0xFE0F, ch == 0xFE0E:
			// skip NUL, ZWJ, variation selectors
		case ch > 0xFFFF:
			b.WriteRune('?')
		default:
			b.WriteRune(ch)
		}
	}
	return b.String()
}

func (r *renderer) handleEmphasis(node *ast.Emphasis, entering bool) {
	if entering {
		style := "I"
		if node.Level == 2 {
			style = "B"
		}
		r.pdf.SetFontStyle(style)
	} else {
		// Restore the ambient base style for the current context:
		// italic inside a blockquote, regular everywhere else.
		if r.blockquoteDepth > 0 {
			r.pdf.SetFontStyle("I")
		} else {
			r.pdf.SetFontStyle("")
		}
	}
}

func (r *renderer) handleCodeSpan(node *ast.CodeSpan) {
	var buf bytes.Buffer
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if t, ok := child.(*ast.Text); ok {
			buf.Write(t.Segment.Value(r.src))
		}
	}
	text := sanitizePDFText(buf.String())

	// Inside a table cell, buffer the code text as a monospace segment.
	if r.curCell != nil {
		r.curCell.appendStyledCode(text, r.currentStyle)
		return
	}

	// Inline code always uses mono, but preserves the surrounding span's color
	// and restores its family, style, and size afterwards.
	oldFamily, oldStyle := r.pdf.GetFontFamily(), r.pdf.GetFontStyle()
	oldSize, _ := r.pdf.GetFontSize()
	r.pdf.SetFont(monoFontFamily, "", oldSize-1)
	r.pdf.Write(lineHeight, text)
	r.pdf.SetFont(oldFamily, oldStyle, oldSize)
}

// --- list handlers ---

func (r *renderer) handleList(node *ast.List, entering bool) {
	if entering {
		// Save the original left margin when entering the outermost list
		if len(r.listStack) == 0 {
			r.savedLeftMargin, _, _, _ = r.pdf.GetMargins()
		}
		r.listStack = append(r.listStack, listState{
			ordered: node.IsOrdered(),
			idx:     node.Start, // use the list's start attribute (e.g. 2 for "2)")
		})
	} else {
		if len(r.listStack) > 0 {
			r.listStack = r.listStack[:len(r.listStack)-1]
		}
		// Only add trailing spacing for top-level lists.
		// Nested lists (parent is a ListItem) get their spacing
		// from the parent ListItem's exit Ln — otherwise Ln(2)
		// stacks with it and creates ~12mm instead of ~5mm.
		if _, isNested := node.Parent().(*ast.ListItem); !isNested {
			r.pdf.Ln(2)
		}
		// Restore original left margin when the outermost list ends
		if len(r.listStack) == 0 {
			r.pdf.SetLeftMargin(r.savedLeftMargin)
		}
	}
}

func (r *renderer) handleListItem(n ast.Node, entering bool) {
	if !entering {
		// Skip trailing Ln for the last item of a nested list.
		// The parent ListItem's trailing Ln already provides the
		// spacing — otherwise we get 5+5=10mm instead of 5mm.
		if n.NextSibling() == nil {
			parent := n.Parent()
			if parent != nil {
				if _, nested := parent.Parent().(*ast.ListItem); nested {
					return
				}
			}
		}
		r.pdf.Ln(lineHeight)
		return
	}
	if len(r.listStack) == 0 {
		return
	}
	state := &r.listStack[len(r.listStack)-1]

	indent := 5.0 * float64(len(r.listStack))
	r.pdf.SetX(marginLeft + indent)
	r.pdf.SetFont(defFontFamily, "", fontSize)

	prefix := "•"
	if state.ordered {
		prefix = fmt.Sprintf("%d.", state.idx)
		state.idx++
	}
	// Use the actual width of the bullet/number + 1mm gap
	bulletW := r.pdf.GetStringWidth(prefix)
	r.pdf.CellFormat(bulletW, lineHeight, prefix, "", 0, "L", false, 0, "")
	textStartX := r.pdf.GetX() + 1
	r.pdf.SetX(textStartX)
	// Set left margin so wrapped lines align with the text after
	// the bullet, not at the page edge.
	r.pdf.SetLeftMargin(textStartX)
}

// --- code block handlers ---

var fenceTitleRE = regexp.MustCompile(`\btitle="([^"]*)"`)

func (r *renderer) handleFencedCodeBlock(node *ast.FencedCodeBlock) {
	r.renderCode(string(node.Language(r.src)), r.collectCodeText(node), r.codeBlockInfo(node))
}

func (r *renderer) handleCodeBlock(node *ast.CodeBlock) {
	r.renderCode("", r.collectCodeText(node), r.codeBlockInfo(node))
}

// codeBlockInfo gathers what warnings need to point at a code block: its
// number, the title="..." fence attribute and its source line.
func (r *renderer) codeBlockInfo(node ast.Node) codeBlockInfo {
	r.codeBlockCount++
	info := codeBlockInfo{index: r.codeBlockCount}
	if fenced, ok := node.(*ast.FencedCodeBlock); ok && fenced.Info != nil {
		seg := fenced.Info.Segment
		if m := fenceTitleRE.FindSubmatch(r.src[seg.Start:seg.Stop]); m != nil {
			info.title = string(m[1])
		}
	}
	if lines := node.Lines(); lines.Len() > 0 {
		info.firstLine = r.sourceLine(lines.At(0).Start)
	}
	return info
}

// sourceLine converts a byte offset in src to a line number in the original
// document (accounting for removed front matter).
func (r *renderer) sourceLine(offset int) int {
	if offset > len(r.src) {
		offset = len(r.src)
	}
	return r.lineOffset + 1 + bytes.Count(r.src[:offset], []byte("\n"))
}

// collectCodeText returns the literal text of a code block. The line break that
// ends the last line is not part of the text; blank lines before it are.
func (r *renderer) collectCodeText(node ast.Node) string {
	lines := node.Lines()
	if lines.Len() == 0 {
		return ""
	}
	var buf bytes.Buffer
	for i := 0; i < lines.Len(); i++ {
		line := lines.At(i)
		buf.Write(line.Value(r.src))
	}
	return strings.TrimSuffix(strings.TrimSuffix(buf.String(), "\n"), "\r")
}

func (r *renderer) warn(w Warning) {
	if r.warnFn != nil {
		r.warnFn(w)
	}
}

// pageCountAlias stands for the total number of pages until the document is
// complete. fpdf replaces it everywhere, including in document text, so it is
// made of private-use characters instead of fpdf's default "{nb}".
const pageCountAlias = "\uF8F0\uF8F1"

// pageNumberOffset is the distance from the bottom of the page to the top of the
// page number.
const pageNumberOffset = 13.0

// drawPageFooter prints "Page N of M" centred inside the bottom margin.
func (r *renderer) drawPageFooter() {
	r.pdf.SetFont(defFontFamily, "", 8)
	r.pdf.SetTextColor(110, 115, 120)
	r.pdf.SetXY(marginLeft, -pageNumberOffset)
	r.pdf.CellFormat(r.width, 5, fmt.Sprintf("Page %d of %s", r.pdf.PageNo(), pageCountAlias), "", 0, "C", false, 0, "")
}

// tokenColor maps chroma token types to PDF RGB colours.
func tokenColor(t chroma.TokenType) (int, int, int) {
	// Use category-based matching for broad coverage
	cat := t.Category()
	sub := t.SubCategory()
	switch {
	case cat == chroma.Keyword:
		return 0, 119, 170 // blue
	case cat == chroma.Comment:
		return 153, 153, 136 // gray-green
	case sub == chroma.LiteralString:
		return 196, 102, 0 // orange
	case sub == chroma.LiteralNumber:
		return 153, 0, 153 // magenta
	case cat == chroma.Name:
		// Sub-groups within Name
		switch {
		case t.InCategory(chroma.NameFunction):
			return 0, 128, 0 // green
		case t.InCategory(chroma.NameClass):
			return 0, 153, 153 // teal
		case t.InCategory(chroma.NameBuiltin):
			return 128, 0, 128 // purple
		default:
			return 0, 0, 0 // black
		}
	case cat == chroma.Operator || cat == chroma.Punctuation:
		return 0, 0, 0 // black
	default:
		return 0, 0, 0 // black default
	}
}

// --- inline HTML handling ---

// parseHTMLTag returns the lowercase tag name and whether it is a closing tag
// for a raw HTML fragment such as "<br>", "<br/>", "</sub>", "<sub>".
func parseHTMLTag(raw string) (name string, closing bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	s = strings.TrimSuffix(strings.TrimSpace(s), "/") // handle self-closing />
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "/") {
		closing = true
		s = strings.TrimSpace(s[1:])
	}
	parts := strings.Fields(s) // first word = tag name; rest = attributes
	if len(parts) == 0 {
		return "", false
	}
	return strings.ToLower(parts[0]), closing
}

// handleRawHTML processes inline HTML nodes for the small set of tags the PDF
// renderer understands: <br> and <sub>/<sup> (with matching closing tags).
// All other tags are silently ignored so they do not break the render.
func (r *renderer) handleRawHTML(node *ast.RawHTML) {
	var buf strings.Builder
	for i := 0; i < node.Segments.Len(); i++ {
		seg := node.Segments.At(i)
		buf.Write(seg.Value(r.src))
	}
	tagName, closing := parseHTMLTag(buf.String())

	switch tagName {
	case "span":
		attrs, spanClosing := parseSpanTag(buf.String())
		if spanClosing || closing {
			r.closeSpan()
		} else {
			r.openSpan(attrs)
		}

	case "br":
		// <br> inside a table cell → newline in the buffered segments
		// (wrapCellSegments splits on \n).  Outside a cell →
		// advance to the next line in the PDF.
		if r.curCell != nil {
			r.curCell.appendText("\n")
		} else {
			r.pdf.Ln(lineHeight)
		}

	case "sub", "sup":
		if r.curCell != nil {
			// Cell text is drawn later, so the cell records the reduced size.
			r.curCell.nestScript(closing)
			return
		}
		if !closing {
			// Push the current font size and shrink to 75%.
			ptSize, _ := r.pdf.GetFontSize()
			r.savedFontSizes = append(r.savedFontSizes, ptSize)
			r.pdf.SetFontSize(ptSize * scriptFontScale)
		} else {
			// Pop and restore the saved font size.
			if n := len(r.savedFontSizes); n > 0 {
				prev := r.savedFontSizes[n-1]
				r.savedFontSizes = r.savedFontSizes[:n-1]
				r.pdf.SetFontSize(prev)
			}
		}
	}
}

// --- inline emoji rendering ---

// textSegment is either a run of plain text or an emoji sequence
// (single rune, ZWJ sequence, or modifier sequence).
type textSegment struct {
	text   string // non-empty when this is a plain-text run
	emojis []rune // non-empty when this is an emoji sequence
}

// splitTextSegments splits s into alternating plain-text and emoji segments.
// It correctly groups ZWJ sequences (e.g. 👩+ZWJ+🎓 → one segment),
// variation selectors (U+FE0F/FE0E), and skin-tone modifiers with their
// base emoji.  Orphan ZWJ / variation selectors are silently dropped.
func splitTextSegments(s string) []textSegment {
	runes := []rune(s)
	n := len(runes)
	var segs []textSegment
	var buf strings.Builder
	i := 0
	for i < n {
		r := runes[i]

		// Orphan modifiers that appear outside an emoji context are dropped.
		if r == 0x200D || r == 0xFE0F || r == 0xFE0E {
			i++
			continue
		}

		if !emoji.IsEmojiRune(r) {
			buf.WriteRune(r)
			i++
			continue
		}

		// Start of an emoji sequence — flush any pending text first.
		if buf.Len() > 0 {
			segs = append(segs, textSegment{text: buf.String()})
			buf.Reset()
		}

		// Collect the base emoji plus any modifiers / ZWJ continuations.
		seq := []rune{r}
		i++
		for i < n {
			next := runes[i]
			switch {
			case next == 0xFE0F || next == 0xFE0E:
				// Variation selector — include, advance.
				seq = append(seq, next)
				i++
			case next == 0x200D && i+1 < n && emoji.IsEmojiRune(runes[i+1]):
				// ZWJ followed by another emoji — include ZWJ + next emoji.
				seq = append(seq, next, runes[i+1])
				i += 2
			case next >= 0x1F3FB && next <= 0x1F3FF:
				// Skin-tone modifier — include.
				seq = append(seq, next)
				i++
			case next == 0x20E3:
				// Combining enclosing keycap — include.
				seq = append(seq, next)
				i++
			default:
				goto doneSeq
			}
		}
	doneSeq:
		segs = append(segs, textSegment{emojis: seq})
	}
	if buf.Len() > 0 {
		segs = append(segs, textSegment{text: buf.String()})
	}
	return segs
}

// renderTextWithEmoji writes s to the PDF, replacing each emoji sequence
// (including ZWJ sequences) with an inline rendered PNG image.
func (r *renderer) renderTextWithEmoji(s string) {
	for _, seg := range splitTextSegments(s) {
		if len(seg.emojis) > 0 {
			r.renderEmojiSequence(seg.emojis)
		} else {
			if t := sanitizePDFText(seg.text); t != "" {
				r.pdf.Write(lineHeight, t)
			}
		}
	}
}

// renderEmojiSequence places a rendered PNG for the given emoji sequence
// inline at the current cursor.  Falls back to the first emoji alone if
// the combined ZWJ render is unavailable, and to '?' if even that fails.
func (r *renderer) renderEmojiSequence(emojis []rune) {
	seqName := emoji.EmojiSequenceKey(emojis)
	imgName := "emoji-" + seqName

	if !r.registeredEmoji[seqName] {
		data, err := emoji.RenderEmojiPNGSeq(emojis)
		if err != nil && len(emojis) > 1 {
			// Combined render not available — fall back to the base emoji alone.
			data, err = emoji.RenderEmojiPNGSeq(emojis[:1])
		}
		if err != nil {
			r.pdf.Write(lineHeight, "?")
			return
		}
		r.pdf.RegisterImageOptionsReader(
			imgName,
			fpdf.ImageOptions{ImageType: "PNG"},
			bytes.NewReader(data),
		)
		r.registeredEmoji[seqName] = true
	}

	// Emoji size: fixed at lineHeight-0.5 (4.5 mm).
	// This guarantees the image always fits within the smallest possible line
	// advance (lineHeight = 5 mm for paragraph text) with a 0.5 mm gap at the
	// bottom — no overlap with the content below, in any heading level or body
	// context. Heading advances are proportionally larger (see handleHeading)
	// so the gap there is even more comfortable.
	emojiSize := lineHeight - 0.5 // 4.5 mm

	x := r.pdf.GetX()
	y := r.pdf.GetY()
	r.pdf.ImageOptions(
		imgName, x, y, emojiSize, emojiSize,
		false, fpdf.ImageOptions{ImageType: "PNG"}, 0, "",
	)
	r.pdf.SetX(x + emojiSize + 0.5)
}

// --- thematic break ---

func (r *renderer) handleThematicBreak(node ast.Node) {
	above, below := 4.0, 4.0
	_, bottomMargin := r.pdf.GetAutoPageBreak()
	_, pageH := r.pdf.GetPageSize()
	bottom := pageH - bottomMargin

	// A document may end with a rule and one line, such as "Generated on …".
	// When only that line would go to a new page, keep it here: reduce the space
	// around the rule and, if that is not enough, use part of the bottom margin.
	if r.pdf.GetY()+above+below+lineHeight > bottom && r.isClosingLine(node.NextSibling()) {
		// The space below the previous block counts as space above the rule.
		y := r.pdf.GetY() - r.trailingGap(node.PreviousSibling())
		limit := pageH - pageNumberOffset
		gap := math.Max(bottom-lineHeight-y, 3)
		gap = math.Min(gap, limit-lineHeight-y)
		if gap > 0 {
			// The closing line is the last block, so nothing else is drawn with
			// the smaller margin.
			r.pdf.SetAutoPageBreak(true, pageNumberOffset-0.1)
			r.pdf.SetY(y)
			// The text has some space above it already, so the rule sits lower.
			above, below = gap*0.6, gap*0.4
		}
	}

	r.pdf.Ln(above)
	x := marginLeft
	y := r.pdf.GetY()
	r.pdf.SetDrawColor(189, 195, 199)
	r.pdf.Line(x, y, x+r.width, y)
	r.pdf.Ln(below)
}

// trailingGap is the empty space that the handler of a block leaves below it.
func (r *renderer) trailingGap(n ast.Node) float64 {
	switch n.(type) {
	case *extast.Table:
		return tableGap
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		if r.collectCodeText(n) != "" { // an empty block draws nothing
			return codeBlockGap
		}
	case *ast.List, *ast.Blockquote:
		return 2
	}
	return 0
}

// isClosingLine reports whether n is the last block of the document and a
// paragraph that takes a single line.
func (r *renderer) isClosingLine(n ast.Node) bool {
	p, ok := n.(*ast.Paragraph)
	if !ok || p.NextSibling() != nil || p.Parent().Kind() != ast.KindDocument {
		return false
	}

	family, style := r.pdf.GetFontFamily(), r.pdf.GetFontStyle()
	size, _ := r.pdf.GetFontSize()
	defer r.pdf.SetFont(family, style, size)

	width, single := 0.0, true
	_ = ast.Walk(p, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.RawHTML:
			single = false // may break the line or change the font
			return ast.WalkStop, nil
		case *ast.CodeSpan:
			r.pdf.SetFont(monoFontFamily, "", fontSize-1)
			for child := node.FirstChild(); child != nil; child = child.NextSibling() {
				if t, ok := child.(*ast.Text); ok {
					width += r.pdf.GetStringWidth(sanitizePDFText(string(t.Segment.Value(r.src))))
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			if node.SoftLineBreak() || node.HardLineBreak() {
				single = false
				return ast.WalkStop, nil
			}
			// Bold is the widest style, so the line is never underestimated.
			r.pdf.SetFont(defFontFamily, "B", fontSize)
			width += r.emojiTextWidth(r.textOf(node))
		}
		return ast.WalkContinue, nil
	})
	const slack = 2.0 // space fpdf keeps free at the end of a line
	return single && width > 0 && width <= r.width-slack
}
