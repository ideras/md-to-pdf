package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	markdown "github.com/ideras/md-to-pdf"
)

// outputDirMode is the permission of an output directory this command creates.
const outputDirMode fs.FileMode = 0o700

type batchInput struct {
	name   string // file name inside the input directory
	output string // output file name
}

type batchSkip struct {
	name   string
	reason string
}

// runBatch converts every eligible Markdown file directly inside
// inputDir into one PDF in outDir. Problems that make the whole run unsafe
// (invalid directories, name collisions, outputs that already exist) are
// reported before anything is written; after that each file is converted
// independently and failures are counted rather than stopping the run.
func runBatch(inputDir, outDir string, overwrite bool, options []markdown.Option, stdout, stderr io.Writer) int {
	inputs, skipped, err := selectInputs(inputDir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if err := prepareOutputs(inputDir, outDir, inputs, overwrite); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	for _, s := range skipped {
		fmt.Fprintf(stdout, "skipped: %s (%s)\n", s.name, s.reason)
	}

	converted, failed, warnings := 0, 0, 0
	for _, in := range inputs {
		name := in.name
		fileOptions := append(append([]markdown.Option(nil), options...),
			markdown.WithWarningHandler(func(w markdown.Warning) {
				warnings++
				// Report the bare file name; the directory is already known.
				w.File = name
				fmt.Fprintf(stderr, "warning: %s\n", w)
			}))
		output := filepath.Join(outDir, in.output)
		err := checkReplaceable(output)
		if err == nil {
			err = markdown.ConvertFile(filepath.Join(inputDir, in.name), output, fileOptions...)
		}
		if err != nil {
			failed++
			fmt.Fprintf(stderr, "failed: %s: %v\n", in.name, err)
			continue
		}
		converted++
		fmt.Fprintf(stdout, "converted: %s -> %s\n", in.name, in.output)
	}

	fmt.Fprintf(stdout, "Batch complete: converted=%d skipped=%d failed=%d warnings=%d\n",
		converted, len(skipped), failed, warnings)
	if failed > 0 {
		return 1
	}
	return 0
}

// selectInputs lists the eligible files in deterministic (byte-wise name) order.
// Only regular .md files directly inside dir qualify; subdirectories are not
// entered. Hidden files and files whose name starts with "_" (by convention
// indexes, drafts and partials rather than documents) are skipped.
func selectInputs(dir string) (inputs []batchInput, skipped []batchSkip, err error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("input directory: %w", err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("input %q is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("read input directory: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(name), ".md") {
			continue
		}
		switch {
		case strings.HasPrefix(name, "_"):
			skipped = append(skipped, batchSkip{name, "name starts with _"})
		case strings.HasPrefix(name, "."):
			skipped = append(skipped, batchSkip{name, "hidden file"})
		case !entry.Type().IsRegular():
			skipped = append(skipped, batchSkip{name, "not a regular file"})
		default:
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			inputs = append(inputs, batchInput{name: name, output: stem + ".pdf"})
		}
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].name < inputs[j].name })
	if len(inputs) == 0 {
		return nil, nil, fmt.Errorf("no eligible Markdown files found in %q", dir)
	}
	return inputs, skipped, nil
}

// collisionKey normalises a file name the way case-insensitive and
// normalisation-insensitive file systems compare names.
func collisionKey(name string) string {
	return cases.Fold().String(norm.NFC.String(name))
}

// prepareOutputs validates the output directory and file names and creates the
// directory if needed. It writes nothing but the (empty, private) directory.
func prepareOutputs(inputDir, outDir string, inputs []batchInput, overwrite bool) error {
	seen := make(map[string]string, len(inputs))
	for _, in := range inputs {
		key := collisionKey(in.output)
		if other, dup := seen[key]; dup {
			return fmt.Errorf("output name collision: %q and %q would both become %q (names compare equal ignoring case or accents)",
				other, in.name, in.output)
		}
		seen[key] = in.name
	}

	info, err := os.Stat(outDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(outDir, outputDirMode); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("output directory: %w", err)
	case !info.IsDir():
		return fmt.Errorf("output path %q exists and is not a directory", outDir)
	}

	inInfo, err := os.Stat(inputDir)
	if err == nil && os.SameFile(inInfo, info) {
		return fmt.Errorf("output directory must be different from the input directory")
	}

	if overwrite {
		return nil
	}
	var existing []string
	for _, in := range inputs {
		if _, err := os.Lstat(filepath.Join(outDir, in.output)); err == nil {
			existing = append(existing, in.output)
		}
	}
	if len(existing) > 0 {
		return fmt.Errorf("%d output file(s) already exist in %q (first: %q); use --overwrite to replace them",
			len(existing), outDir, existing[0])
	}
	return nil
}
