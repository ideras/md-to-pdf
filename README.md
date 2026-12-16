# md-to-pdf

`md2pdf` is a Go library and command-line tool for rendering Markdown as PDF with embedded Unicode, monospace, and emoji fonts.

## Library

```go
import (
    "bytes"

    md2pdf "github.com/ideras/md-to-pdf"
)

var pdf bytes.Buffer
if err := md2pdf.Convert([]byte("# Report\n"), &pdf); err != nil {
    // handle error
}
```

For file-based conversion:

```go
err := md2pdf.ConvertFile("report.md", "report.pdf")
```

### Custom fonts and inline spans

Load custom TrueType fonts explicitly and supply the resulting registry to a conversion:

```go
fonts, err := md2pdf.LoadFontRegistry("fonts.toml")
if err != nil { /* handle invalid configuration */ }
err = md2pdf.ConvertFile("report.md", "report.pdf", md2pdf.WithFontRegistry(fonts))
```

```toml
[[fonts]]
name = "serif"
regular = "/path/Merriweather-Regular.ttf"
bold = "/path/Merriweather-Bold.ttf"
italic = "/path/Merriweather-Italic.ttf"
bold_italic = "/path/Merriweather-BoldItalic.ttf"
```

`regular` is required; missing variants fall back to it. The built-in `default`
and `mono` roles cannot be replaced. Markdown may use direct span attributes:
`<span color="#336699" background="yellow" font="serif">text</span>`.
Supported colors are `#rgb`, `#rrggbb`, and common named CSS colors. Flow-text
backgrounds are best-effort for a single line only; backgrounds that would wrap
are skipped rather than painted inaccurately.

Both entry points accept optional `md2pdf.Option` values.

### Document header

Add a title and PNG logo above the rendered Markdown. The logo is provided as
bytes so applications can embed it with `go:embed`:

```go
err := md2pdf.Convert(markdown, output,
    md2pdf.WithHeader(md2pdf.Header{
        Title:   "Lotificacion Deras",
        LogoPNG: logoPNG,
    }),
)
```

### Dense tables

Use a smaller table font and omit cell borders for compact reports. Header and
alternating-row backgrounds are retained for readability:

```go
err := md2pdf.Convert(markdown, output,
    md2pdf.WithTableStyle(md2pdf.TableStyle{
        FontSize:   8, // supported range: 5–11 pt
        Borderless: true,
    }),
)
```

### Front matter

A Markdown file may start with YAML front matter: a block between `---` lines on the
very first line of the document.

```md
---
title: My notes
tags: [a, b]
---

# My notes
```

`WithStripFrontMatter` leaves it out of the PDF, whatever keys it has:

```go
err := md2pdf.ConvertFile("notes.md", "notes.pdf", md2pdf.WithStripFrontMatter())
if errors.Is(err, md2pdf.ErrFrontMatter) {
    // the document starts with "---" but the block is not front matter
}
```

- A document without front matter is converted normally.
- Only the block at the top is removed. Later `---` thematic breaks and YAML inside
  code blocks are untouched.
- `---` can also be an ordinary thematic break. When the first line is `---` and the
  block is not closed, is not valid YAML or is not a list of `key: value` pairs, the
  conversion fails and writes no PDF, because removing the block could delete text.
  The error gives the reason but never repeats the block's content.

Without the option the block is printed as ordinary text, and a
`WarningFrontMatterVisible` warning says so.

### Page numbers

`WithPageNumbers` prints "Page N of M" in the bottom margin of every page. It can be
combined with `WithHeader`.

### Warnings

`WithWarningHandler` receives a `Warning` (`File`, `Code`, `Location`, `Message`) for
content that may not look as intended. Conversion still succeeds, and without a handler
warnings are discarded. Warnings say *where* (for example
`code block 3 ("main.go"), line 57`, where the name comes from a `title="main.go"`
attribute on the fence) and *what*, but never quote the document.

The code font cannot draw every character. Supplementary-plane characters (emoji),
characters the font lacks (CJK, many symbols), and invalid UTF-8 are drawn as a visible
U+FFFD replacement character; invisible formatting characters the font cannot represent
(zero-width joiners, variation selectors) are omitted. Each such block gets a
`WarningUnsupportedCharacters` warning with the affected code points. Emoji in ordinary
prose and tables are drawn normally.

### File output

`ConvertFile` writes to a temporary file in the destination directory and renames it
into place only after rendering succeeded, so a failed conversion never leaves a partial
PDF or damages a previous one. An existing output file is replaced and keeps its
permissions. An output path that is the input file is an error.

## CLI

```sh
md2pdf [options] input.md [output.pdf]
md2pdf [options] --batch --outdir pdfs/ [--overwrite] input-dir/
```

| Option | Effect |
|---|---|
| `--strip-front-matter` | Leave the YAML front matter out of the PDF |
| `--page-numbers` | Print "Page N of M" at the bottom of every page |
| `--font-config fonts.toml` | Load custom fonts |
| `--batch` | Convert every `.md` file in a directory |
| `--outdir dir` | Output directory for `--batch` |
| `--overwrite` | With `--batch`, replace existing PDFs |
| `--version` | Print the version and exit |

From a checkout, use `go run ./cmd/md2pdf` in place of `md2pdf`.

Options must come before the file name; one written after it is rejected instead of being
taken as the output path. For a file whose own name starts with a dash write `./-name.md`
or put `--` before it.

### One file

If the output path is omitted, the CLI replaces the input extension with `.pdf`. An
existing PDF is replaced, but an existing file that is not a PDF never is. The second
argument is always the output, so a name ending in `.md` or `.markdown` is rejected:
`md2pdf *.md` cannot overwrite a Markdown file.

### A whole directory

`--batch` converts the `.md` files **directly inside** the input directory (no
recursion), in filename order, and writes `<same name>.pdf` into `--outdir`.

- Hidden files, files whose name starts with `_` (such as `_index.md`) and symlinks are
  skipped and listed as `skipped:`.
- `--outdir` must differ from the input directory. If missing it is created with mode
  `0700`; an existing directory keeps its permissions.
- Nothing is written if there is no file to convert, if two outputs would have the same
  name on a case-insensitive file system, or if any output already exists (unless
  `--overwrite` is given).
- After that every file is converted independently. A file that fails is reported as
  `failed: <name>: <reason>` and the rest continue.
- The run ends with `Batch complete: converted=N skipped=N failed=N warnings=N`.

### Exit status

`0` success, `1` when a conversion or input check failed, `2` for command-line usage
errors. Warnings are printed to stderr and do not change the exit status.

### Rendering conventions in the PDF

- **Code blocks** (fenced with any language, no language, an unknown language, or
  indented) share one layout. Lines longer than the box are wrapped to the printable
  width — at a space when the next word fits on a line, otherwise at the column limit —
  so no character is clipped, dropped, duplicated or reordered. Whitespace is never
  consumed by a wrap. Blocks continue across pages one complete line at a time.
- **Continuation marker.** A small grey hook arrow in the left margin, *outside* the
  code box, marks a visual line that continues the previous line. A line without the
  arrow starts a new line of the source. The arrow is drawn as vector artwork,
  not text, so it never appears in copied or extracted text.
- **Tabs** are expanded to tab stops every 4 monospace columns for the PDF only; the
  source is not changed. Repeated spaces and indentation keep their width, and blank
  lines are kept, including those at the end of a block.
- **Syntax highlighting** is kept for recognised languages. It is applied only when the
  highlighter reproduces the source exactly; otherwise (and for unknown languages) the
  block is plain monospace text.
- **Headings** stay on the same page as the start of the content that follows them.
- **Tables across pages.** The header row is repeated on every page the table continues
  on, and is never left at the bottom of a page without a row below it. A row that fits
  on one page is kept whole. A taller row is split between lines: it starts in the space
  left on the page and continues on the next ones, and its shorter cells stay blank there.
- **Long words in table cells** (identifiers, paths, URLs) widen their column, up to an
  equal share of the table width. A word that still does not fit is broken after
  punctuation (`cv::` / `INTER_` / `AREA`), and between letters only as a last resort.
- **`<br>`, `<sub>` and `<sup>`** work in text and in table cells. `<sub>` and `<sup>`
  reduce the font size to 75% but do not move the baseline.
- **Closing line.** When a document ends with a `---` rule and a one-line paragraph, such
  as "Generated on …", the two stay with the content above them instead of taking a page
  of their own. The space around the rule shrinks and, if needed, the line uses the top of
  the bottom margin, above the page number. Longer closing paragraphs are not adjusted.
- **Markdown escapes** in normal text display as CommonMark specifies:
  `\(Análisis\)` shows as `(Análisis)`, `a\. Literales` as `a. Literales`, and `&amp;`
  as `&`. Inline and fenced code stay literal.

## Versions

The version is the git tag; it is not written anywhere in the source. Go stamps it into
the binary at build time and `md2pdf --version` prints it:

| Build | Example |
|---|---|
| Of a tagged commit, or `go install github.com/ideras/md-to-pdf/cmd/md2pdf@v0.2.1` | `v0.2.1` |
| Of a commit after the tag | `v0.2.2-0.<date>-<commit>` |
| With uncommitted changes | `v0.2.1+dirty` |
| With `go run`, or without git information | `(devel)` |

To release a version, tag the commit and build from it:

```sh
git tag -a v0.3.0 -m "v0.3.0"
git push origin v0.3.0
go install ./cmd/md2pdf
```

Tags must have the form `vX.Y.Z`. From `v2.0.0` on, Go also requires the module path in
`go.mod` to end in `/v2`; otherwise it ignores the tag.

## Project layout

- `md2pdf.go`, `output.go` — public library API and safe file output
- `cmd/md2pdf` — command-line application (single file and batch)
- `internal/frontmatter` — YAML front matter detection and removal
- `internal/renderer` — Markdown, code-block layout and table rendering
- `internal/emoji` — emoji detection and rasterization
- `internal/fonts` — embedded font assets

## Tests

```sh
go test ./...
```

All fixtures are synthetic. The PDF-level checks (text, ordering, page numbers and word
bounding boxes) use `pdftotext` and `pdfinfo` from poppler-utils; when they are not
installed those tests are reported as skipped with the reason (`go test -v` shows it)
and the Go-level layout, geometry and CLI tests still run.
