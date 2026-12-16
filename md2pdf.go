// Package md2pdf renders Markdown documents as PDF files.
package md2pdf

import (
	"fmt"
	"io"
	"os"

	"github.com/ideras/md-to-pdf/internal/frontmatter"
	"github.com/ideras/md-to-pdf/internal/renderer"
)

// Option configures a conversion. Options are applied in the order provided.
type Option func(*options)

type options struct {
	fonts            *FontRegistry
	tableStyle       TableStyle
	header           Header
	stripFrontMatter bool
	pageNumbers      bool
	warn             func(Warning)
}

// ErrFrontMatter is matched (with errors.Is) by the error WithStripFrontMatter
// causes when a document starts with "---" but the block is not front matter.
var ErrFrontMatter = frontmatter.ErrInvalid

// WarningUnsupportedCharacters is the Code of a Warning about characters that
// the PDF fonts cannot draw.
const WarningUnsupportedCharacters = renderer.WarningUnsupportedCharacters

// WarningFrontMatterVisible is the Code of a Warning raised when a document has
// YAML front matter and is converted without WithStripFrontMatter, which prints
// the block into the PDF as ordinary text.
const WarningFrontMatterVisible = "front-matter-visible"

// Warning reports content that may not look as intended in the PDF. Conversion
// still succeeds. Warnings say where the problem is and never quote the text.
type Warning struct {
	// File is the input path when the warning comes from ConvertFile; it is
	// empty for Convert.
	File string
	// Code identifies the kind of problem, for example
	// WarningUnsupportedCharacters.
	Code string
	// Location locates the problem, such as `code block 3, line 12`. A block with
	// a title="..." attribute is also named: `code block 3 ("main.go"), line 12`.
	Location string
	// Message describes the problem without quoting the document.
	Message string
}

// String formats the warning on one line.
func (w Warning) String() string {
	out := ""
	if w.File != "" {
		out = w.File + ": "
	}
	if w.Location != "" {
		out += w.Location + ": "
	}
	return out + w.Message
}

// WithStripFrontMatter leaves the YAML front matter out of the PDF: the block
// between "---" lines that may start a document. Any keys are accepted and none
// are used. A document without front matter is converted normally.
//
// A leading "---" can also be an ordinary thematic break. When the block after
// it is not closed or is not a YAML mapping, the conversion fails with an error
// matching ErrFrontMatter instead of guessing which text to remove.
func WithStripFrontMatter() Option {
	return func(cfg *options) { cfg.stripFrontMatter = true }
}

// WithPageNumbers prints "Page N of M" in the bottom margin of every page.
func WithPageNumbers() Option {
	return func(cfg *options) { cfg.pageNumbers = true }
}

// WithWarningHandler registers a function that receives each Warning in document
// order. Without a handler warnings are discarded.
func WithWarningHandler(handler func(Warning)) Option {
	return func(cfg *options) { cfg.warn = handler }
}

// TableStyle controls how Markdown tables are rendered. A zero value preserves
// the default table appearance.
type TableStyle struct {
	// FontSize sets the table body font size in points. Values outside the
	// supported range (5 through 11) use the default size.
	FontSize float64
	// Borderless omits cell outlines while retaining header and alternating-row
	// backgrounds for readable dense reports.
	Borderless bool
	// ColumnWeights optionally biases horizontal width distribution across the
	// table's columns. Columns with a positive weight share the page width left
	// after unweighted columns keep their natural content width, proportionally
	// to their weights (never below their minimum readable width). Columns with
	// a zero weight keep their natural width. Only relative ratios matter, and
	// fewer entries than columns behave as if the missing entries were zero. A
	// nil slice preserves the default content-driven layout.
	ColumnWeights []float64
}

// WithTableStyle applies table-specific rendering settings to a conversion.
func WithTableStyle(style TableStyle) Option {
	return func(cfg *options) { cfg.tableStyle = style }
}

// Header adds a title and optional PNG logo above the Markdown document.
type Header struct {
	Title   string
	LogoPNG []byte
}

// WithHeader adds a document header to a conversion.
func WithHeader(header Header) Option {
	return func(cfg *options) { cfg.header = header }
}

// Convert renders Markdown source to PDF and writes it to w.
func Convert(src []byte, w io.Writer, opts ...Option) error {
	if w == nil {
		return fmt.Errorf("PDF output writer is nil")
	}
	cfg := applyOptions(opts)
	return convert(src, w, &cfg, "")
}

func applyOptions(opts []Option) options {
	cfg := options{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// convert renders src to w. file names the input in warnings and may be empty.
func convert(src []byte, w io.Writer, cfg *options, file string) error {
	removedLines := 0
	body, lines, err := frontmatter.Strip(src)
	if cfg.stripFrontMatter {
		if err != nil {
			return err
		}
		src, removedLines = body, lines
	} else if err == nil && lines > 0 && cfg.warn != nil {
		cfg.warn(Warning{
			File:     file,
			Code:     WarningFrontMatterVisible,
			Location: "front matter",
			Message:  "the YAML block at the top of the document is printed in the PDF; use --strip-front-matter (WithStripFrontMatter) to leave it out",
		})
	}

	var warn func(renderer.Warning)
	if cfg.warn != nil {
		warn = func(rw renderer.Warning) {
			cfg.warn(Warning{File: file, Code: rw.Code, Location: rw.Location, Message: rw.Message})
		}
	}

	return renderer.Render(src, w, renderer.Options{
		Fonts: cfg.fonts.rendererRoles(),
		TableStyle: renderer.TableStyle{
			FontSize:      cfg.tableStyle.FontSize,
			Borderless:    cfg.tableStyle.Borderless,
			ColumnWeights: cfg.tableStyle.ColumnWeights,
		},
		Header: renderer.Header{
			Title:   cfg.header.Title,
			LogoPNG: cfg.header.LogoPNG,
		},
		PageNumbers:      cfg.pageNumbers,
		SourceLineOffset: removedLines,
		Warn:             warn,
	})
}

// ConvertFile reads a Markdown file and writes a PDF, replacing an existing
// output file. The output is replaced only once rendering has succeeded, so a
// failed conversion leaves a previous PDF as it was. An output path that is the
// input file itself is an error.
func ConvertFile(inputPath, outputPath string, opts ...Option) error {
	cfg := applyOptions(opts)
	src, err := os.ReadFile(inputPath)
	if err != nil {
		return fmt.Errorf("read markdown file: %w", err)
	}
	if sameFile(inputPath, outputPath) {
		return fmt.Errorf("output path %q is the input file", outputPath)
	}
	return writeOutput(outputPath, func(w io.Writer) error {
		return convert(src, w, &cfg, inputPath)
	})
}
