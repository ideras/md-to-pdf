// Command md2pdf converts Markdown files to PDF.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	markdown "github.com/ideras/md-to-pdf"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usageText = `Usage:
  md2pdf [options] <markdown-file> [output-pdf]
  md2pdf [options] --batch --outdir <output-dir> [--overwrite] <input-dir>
  md2pdf --version

Options must come before the file or directory name. Without --batch, ONE file is
converted per run: the optional second argument is the output PDF, never another
input.

Options:
`

// config holds the parsed command line.
type config struct {
	fontConfig       string
	stripFrontMatter bool
	pageNumbers      bool
	batch            bool
	outdir           string
	overwrite        bool
	args             []string
	// terminated is true when the arguments were ended with "--", after which
	// names that start with "-" are ordinary file names.
	terminated bool
}

// run executes the command and returns the process exit status: 0 on success,
// 1 when a conversion or input check failed and 2 for a usage error.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("md2pdf", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg config
	fs.StringVar(&cfg.fontConfig, "font-config", "", "path to a TOML custom-font configuration")
	fs.BoolVar(&cfg.stripFrontMatter, "strip-front-matter", false,
		"leave the YAML front matter (a leading block between --- lines) out of the PDF")
	fs.BoolVar(&cfg.pageNumbers, "page-numbers", false, "print \"Page N of M\" at the bottom of every page")
	fs.BoolVar(&cfg.batch, "batch", false, "convert every .md file directly inside the input directory (requires --outdir)")
	fs.StringVar(&cfg.outdir, "outdir", "", "output directory for --batch (created with mode 0700 if missing)")
	fs.BoolVar(&cfg.overwrite, "overwrite", false, "with --batch, replace existing output PDFs (never replaces non-PDF files)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usageText)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "md2pdf %s\n", version())
		return 0
	}
	cfg.args = fs.Args()
	if consumed := args[:len(args)-len(cfg.args)]; len(consumed) > 0 {
		cfg.terminated = consumed[len(consumed)-1] == "--"
	}

	if msg := cfg.validate(); msg != "" {
		fmt.Fprintf(stderr, "Error: %s\n", msg)
		fs.Usage()
		return 2
	}

	var options []markdown.Option
	if cfg.fontConfig != "" {
		registry, err := markdown.LoadFontRegistry(cfg.fontConfig)
		if err != nil {
			fmt.Fprintf(stderr, "Error loading font config: %v\n", err)
			return 1
		}
		options = append(options, markdown.WithFontRegistry(registry))
	}
	if cfg.stripFrontMatter {
		options = append(options, markdown.WithStripFrontMatter())
	}
	if cfg.pageNumbers {
		options = append(options, markdown.WithPageNumbers())
	}

	if cfg.batch {
		return runBatch(cfg.args[0], cfg.outdir, cfg.overwrite, options, stdout, stderr)
	}
	return runSingle(cfg, options, stdout, stderr)
}

// validate checks flag and argument combinations and returns a message for the
// first problem, or "" when the command line is valid.
func (c config) validate() string {
	switch {
	case c.flagLikeArgument() != "":
		return fmt.Sprintf("unexpected argument %q looks like a flag: flags must come BEFORE the file or "+
			"directory name (for a file whose name starts with \"-\", write ./name or put -- before it)",
			c.flagLikeArgument())
	case c.batch && c.outdir == "":
		return "--batch requires --outdir <output-dir>"
	case !c.batch && c.outdir != "":
		return "--outdir is only valid with --batch"
	case !c.batch && c.overwrite:
		return "--overwrite is only valid with --batch (a single-file run always replaces an existing PDF)"
	case c.batch && len(c.args) != 1:
		return "--batch takes exactly one input directory"
	case !c.batch && (len(c.args) < 1 || len(c.args) > 2):
		return "expected <markdown-file> [output-pdf]; md2pdf converts one file per run " +
			"(use --batch to convert a directory)"
	case !c.batch && len(c.args) == 2 && isMarkdownName(c.args[1]):
		return fmt.Sprintf("output path %q is a Markdown file: the second argument is the output PDF, "+
			"not another input; md2pdf converts one file per run "+
			"(use --batch to convert a directory)", c.args[1])
	}
	return ""
}

// flagLikeArgument returns the first positional argument that starts with "-"
// (a flag written after the file name, which the flag package leaves among the
// positional arguments), or "" if there is none or "--" was used.
func (c config) flagLikeArgument() string {
	if c.terminated {
		return ""
	}
	for _, arg := range c.args {
		if len(arg) > 1 && strings.HasPrefix(arg, "-") {
			return arg
		}
	}
	return ""
}

func runSingle(cfg config, options []markdown.Option, stdout, stderr io.Writer) int {
	input := cfg.args[0]
	output := strings.TrimSuffix(input, filepath.Ext(input)) + ".pdf"
	if len(cfg.args) == 2 {
		output = cfg.args[1]
	}

	if err := checkReplaceable(output); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	warnings := 0
	options = append(options, markdown.WithWarningHandler(func(w markdown.Warning) {
		warnings++
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}))
	if err := markdown.ConvertFile(input, output, options...); err != nil {
		fmt.Fprintf(stderr, "Error: %s: %v\n", input, err)
		return 1
	}

	fmt.Fprintf(stdout, "PDF created: %s\n", output)
	if warnings > 0 {
		fmt.Fprintf(stdout, "%d warning(s)\n", warnings)
	}
	return 0
}
