package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// isMarkdownName reports whether path names a Markdown file by extension. A PDF
// is never written to such a name on purpose; it is what happens when a second
// input file (for example from `md2pdf *.md`) lands in the output position.
func isMarkdownName(path string) bool {
	ext := filepath.Ext(path)
	return strings.EqualFold(ext, ".md") || strings.EqualFold(ext, ".markdown")
}

// checkReplaceable refuses to replace an existing regular file that has content
// but is not a PDF (a text file, a Markdown source, ...). Replacing an existing
// PDF, creating a new file, writing to an empty file and writing to devices or
// pipes such as /dev/null or /dev/stdout are unaffected. Symlinks are followed,
// because the conversion would write through them.
func checkReplaceable(output string) error {
	info, err := os.Stat(output)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return nil // let the conversion report the real problem
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	f, err := os.Open(output)
	if err != nil {
		return nil
	}
	defer f.Close()
	magic := make([]byte, 5)
	n, _ := io.ReadFull(f, magic)
	if bytes.Equal(magic[:n], []byte("%PDF-")) {
		return nil
	}
	return fmt.Errorf("refusing to replace %q: it already exists and is not a PDF file "+
		"(check the output argument; remove the file first if you really want to replace it)", output)
}
