package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"
)

// Everything here is synthetic: fake names and fake identifiers.
const (
	fakeAccount = "ACCT-FAKE-001122"
	fakeSession = "SESSION-FAKE-ZZ9"
	secretCode  = "SECRET_CODE_TOKEN"
)

// fakeDoc is a document with front matter and one code block.
func fakeDoc(author, code string) string {
	return `---
title: Synthetic notes
author: "` + author + `"
account: "` + fakeAccount + `"
session: "` + fakeSession + `"
date: "2000-01-01T00:00:00Z"
---

# Notes \(Análisis\) — ` + author + `

` + "```c++ title=\"main.cpp\"\n" + code + "\n```\n"
}

func writeDoc(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

// cli runs the command in-process and returns its exit status and output.
func cli(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func assertNoSensitiveOutput(t *testing.T, outputs ...string) {
	t.Helper()
	for _, out := range outputs {
		for _, secret := range []string{fakeAccount, fakeSession, secretCode, "2000-01-01"} {
			assert.NotContains(t, out, secret, "sensitive value in the command output")
		}
	}
}

func hashDir(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	sums := map[string][32]byte{}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		sums[e.Name()] = sha256.Sum256(data)
	}
	return sums
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func isPDF(t *testing.T, path string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return bytes.HasPrefix(data, []byte("%PDF-")) && len(data) > 1000
}

// --- single-file mode -----------------------------------------------------------

func TestSingleFile_LegacyInvocationStillWorks(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "doc.md", "# Plain\n\nText.\n")

	code, stdout, stderr := cli(t, in)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "PDF created: "+filepath.Join(dir, "doc.pdf")+"\n", stdout)
	assert.True(t, isPDF(t, filepath.Join(dir, "doc.pdf")))

	custom := filepath.Join(dir, "custom.pdf")
	code, stdout, stderr = cli(t, in, custom)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, custom)
	assert.True(t, isPDF(t, custom))

	// The legacy contract replaces an existing output.
	code, _, stderr = cli(t, in, custom)
	assert.Equal(t, 0, code, stderr)
}

func TestSingleFile_WarnsWhenFrontMatterIsPrinted(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "doc.md", fakeDoc("Fake Author", "int x;"))
	code, stdout, stderr := cli(t, in)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "warning:")
	assert.Contains(t, stderr, "--strip-front-matter")
	assert.Contains(t, stdout, "PDF created:")
	assert.Contains(t, stdout, "1 warning(s)")
	assertNoSensitiveOutput(t, stdout, stderr)
}

func TestSingleFile_FontConfigStillWorks(t *testing.T) {
	dir := t.TempDir()
	assets, err := filepath.Abs(filepath.Join("..", "..", "internal", "fonts", "assets", "DejaVuSans.ttf"))
	require.NoError(t, err)
	config := writeDoc(t, dir, "fonts.toml", fmt.Sprintf("[[fonts]]\nname = \"serif\"\nregular = %q\n", assets))
	in := writeDoc(t, dir, "doc.md", "# Fonts\n\n<span font=\"serif\">custom</span>\n")

	code, _, stderr := cli(t, "--font-config", config, in)
	require.Equal(t, 0, code, stderr)
	assert.True(t, isPDF(t, filepath.Join(dir, "doc.pdf")))

	code, _, stderr = cli(t, "--font-config", filepath.Join(dir, "missing.toml"), in)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "Error loading font config")
}

func TestUsageErrors(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "a.md", "# a\n")
	cases := map[string][]string{
		"no arguments":            {},
		"too many arguments":      {in, "x.pdf", "extra"},
		"batch without outdir":    {"--batch", dir},
		"outdir without batch":    {"--outdir", dir, in},
		"overwrite without batch": {"--overwrite", in},
		"batch with two inputs":   {"--batch", "--outdir", dir, dir, dir},
		"unknown flag":            {"--no-such-flag", in},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := cli(t, args...)
			assert.Equal(t, 2, code, stderr)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "Usage:")
		})
	}
	code, _, _ := cli(t, "-h")
	assert.Equal(t, 0, code)
}

func TestVersion_IsPrintedWithoutConvertingAnything(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "doc.md", "# Doc\n")
	for _, args := range [][]string{{"--version"}, {"-version"}, {"--version", in}} {
		code, stdout, stderr := cli(t, args...)
		assert.Equal(t, 0, code)
		assert.Regexp(t, `^md2pdf \S+\n$`, stdout)
		assert.Empty(t, stderr)
	}
	assert.Equal(t, []string{"doc.md"}, listDir(t, dir))
}

func TestSingleFile_StripFrontMatterAndPageNumbers(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "Fake Notes.md", fakeDoc("Fake Author", "int x;"))
	out := filepath.Join(dir, "Fake Notes.pdf")

	for i := 0; i < 2; i++ { // the second run replaces the PDF of the first
		code, stdout, stderr := cli(t, "--strip-front-matter", "--page-numbers", in)
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, "PDF created: "+out+"\n", stdout)
		assert.Empty(t, stderr, "there is nothing to warn about")
		assert.True(t, isPDF(t, out))
	}

	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed: the PDF text was NOT checked")
	}
	text, err := exec.Command("pdftotext", "-layout", out, "-").Output()
	require.NoError(t, err)
	assert.Contains(t, string(text), "Notes (Análisis) — Fake Author")
	assert.Contains(t, string(text), "Page 1 of 1")
	assertNoSensitiveOutput(t, string(text))
}

func TestSingleFile_StripFrontMatterRefusesWhatIsNotFrontMatter(t *testing.T) {
	dir := t.TempDir()
	bad := writeDoc(t, dir, "bad.md", "---\naccount: ["+fakeAccount+"\n---\n# T\n")
	code, stdout, stderr := cli(t, "--strip-front-matter", bad)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "bad.md: front matter:")
	assertNoSensitiveOutput(t, stdout, stderr)
	assert.Equal(t, []string{"bad.md"}, listDir(t, dir), "no PDF and no temporary file")
}

func TestSingleFile_ReportsWarningsWithoutQuotingTheDocument(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "w.md", fakeDoc("Fake Author", "int a;\n// \U0001F680 "+secretCode))
	code, stdout, stderr := cli(t, "--strip-front-matter", in)
	require.Equal(t, 0, code, "warnings do not change the exit status: %s", stderr)
	assert.Contains(t, stderr, "w.md: code block 1 (\"main.cpp\"), line 13: ", "lines are counted in the original file")
	assert.Contains(t, stderr, "U+1F680")
	assert.Contains(t, stdout, "1 warning(s)")
	assertNoSensitiveOutput(t, stdout, stderr)
}

// --- batch mode -------------------------------------------------------------------

func batchFixture(t *testing.T) (inDir string) {
	t.Helper()
	inDir = t.TempDir()
	for _, n := range []string{"Ana María Núñez.md", "Bob_Example.md", "Carla Pérez 2.MD"} {
		writeDoc(t, inDir, n, fakeDoc(strings.TrimSuffix(n, filepath.Ext(n)), "int value = 1;"))
	}
	writeDoc(t, inDir, "_index.md", "# Index\n\n"+fakeAccount+"\n")
	writeDoc(t, inDir, "notes.txt", "not markdown")
	return inDir
}

func TestBatch_ConvertsEveryFileAndSkipsUnderscoreAndHiddenFiles(t *testing.T) {
	inDir := batchFixture(t)
	require.NoError(t, os.Mkdir(filepath.Join(inDir, "sub"), 0o755))
	writeDoc(t, filepath.Join(inDir, "sub"), "Nested.md", fakeDoc("Nested", "x"))
	writeDoc(t, inDir, ".hidden.md", fakeDoc("Hidden", "x"))
	before := hashDir(t, inDir)

	outDir := filepath.Join(t.TempDir(), "pdfs", "private")
	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	require.Equal(t, 0, code, stderr)

	assert.Equal(t, []string{"Ana María Núñez.pdf", "Bob_Example.pdf", "Carla Pérez 2.pdf"}, listDir(t, outDir),
		"one PDF per file with the input basename; no underscore, hidden, nested or non-Markdown files")
	for _, n := range listDir(t, outDir) {
		assert.True(t, isPDF(t, filepath.Join(outDir, n)), n)
	}
	assert.Contains(t, stdout, "Batch complete: converted=3 skipped=2 failed=0 warnings=0")
	assert.Contains(t, stdout, "skipped: _index.md (name starts with _)")
	assert.Contains(t, stdout, "skipped: .hidden.md")

	// Deterministic order: byte-wise by file name.
	order := []int{
		strings.Index(stdout, "converted: Ana María Núñez.md"),
		strings.Index(stdout, "converted: Bob_Example.md"),
		strings.Index(stdout, "converted: Carla Pérez 2.MD"),
	}
	assert.True(t, sort.IntsAreSorted(order) && order[0] >= 0, "files are converted in a deterministic order: %v", order)

	assert.Equal(t, before, hashDir(t, inDir), "source files are never modified")
	assertNoSensitiveOutput(t, stdout, stderr)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(outDir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "a directory created by the command is private")
		parent, _ := os.Stat(filepath.Dir(outDir))
		assert.Equal(t, os.FileMode(0o700), parent.Mode().Perm(), "so are the parents it had to create")
	}
}

func TestBatch_DoesNotChangeAnExistingOutputDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits do not apply on Windows")
	}
	inDir := batchFixture(t)
	outDir := t.TempDir()
	require.NoError(t, os.Chmod(outDir, 0o755))

	code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	require.Equal(t, 0, code, stderr)
	info, err := os.Stat(outDir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm(), "pre-existing directories keep their permissions")
}

func TestBatch_InvalidInputsAreReportedClearly(t *testing.T) {
	t.Run("missing input directory", func(t *testing.T) {
		code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", filepath.Join(t.TempDir(), "o"), filepath.Join(t.TempDir(), "nope"))
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "input directory")
	})
	t.Run("input is a file", func(t *testing.T) {
		f := writeDoc(t, t.TempDir(), "a.md", fakeDoc("A", "x"))
		code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", filepath.Join(t.TempDir(), "o"), f)
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "not a directory")
	})
	t.Run("empty directory", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "o")
		code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", out, t.TempDir())
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "no eligible")
		assert.NotContains(t, stdout, "Batch complete", "zero conversions must never be reported as success")
		_, err := os.Stat(out)
		assert.True(t, os.IsNotExist(err), "nothing is created when there is nothing to convert")
	})
	t.Run("only skipped files", func(t *testing.T) {
		dir := t.TempDir()
		writeDoc(t, dir, "_index.md", "# Index\n")
		code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", filepath.Join(t.TempDir(), "o"), dir)
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "no eligible")
	})
	t.Run("output is a file", func(t *testing.T) {
		inDir := batchFixture(t)
		f := writeDoc(t, t.TempDir(), "out", "file")
		code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", f, inDir)
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "not a directory")
	})
	t.Run("output is the input directory", func(t *testing.T) {
		inDir := batchFixture(t)
		before := listDir(t, inDir)
		code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", inDir, inDir)
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "different from the input directory")
		assert.Equal(t, before, listDir(t, inDir))
	})
}

func TestBatch_PartialFailureKeepsGoingAndExitsNonZero(t *testing.T) {
	inDir := t.TempDir()
	writeDoc(t, inDir, "Good_One.md", fakeDoc("Good One", "int a;"))
	writeDoc(t, inDir, "Bad_Rule.md", "---\n\nText with "+fakeAccount+" between rules.\n\n---\n# T\n")
	writeDoc(t, inDir, "Bad_Yaml.md", "---\ntags: [oops\nsession: "+fakeSession+"\n---\n# T\n")
	writeDoc(t, inDir, "Good_Two.md", fakeDoc("Good Two", "int b;"))
	before := hashDir(t, inDir)
	outDir := filepath.Join(t.TempDir(), "pdfs")

	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	assert.Equal(t, 1, code)
	assert.Equal(t, []string{"Good_One.pdf", "Good_Two.pdf"}, listDir(t, outDir), "independent conversions still succeed; failures leave nothing behind")
	assert.Contains(t, stdout, "converted=2 skipped=0 failed=2 warnings=0")
	assert.Contains(t, stderr, "failed: Bad_Rule.md")
	assert.Contains(t, stderr, "failed: Bad_Yaml.md")
	assertNoSensitiveOutput(t, stdout, stderr)
	assert.Equal(t, before, hashDir(t, inDir))
}

func TestBatch_WarningsAreCountedButDoNotFail(t *testing.T) {
	inDir := t.TempDir()
	writeDoc(t, inDir, "Emoji.md", fakeDoc("Emoji", "// \U0001F680 "+secretCode))
	writeDoc(t, inDir, "Plain.md", fakeDoc("Plain", "int a;"))
	outDir := filepath.Join(t.TempDir(), "pdfs")

	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	assert.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "converted=2 skipped=0 failed=0 warnings=1")
	assert.Contains(t, stderr, "warning: Emoji.md: code block 1 (\"main.cpp\")")
	assert.NotContains(t, stderr, "Plain")
	assertNoSensitiveOutput(t, stdout, stderr)
}

func TestBatch_ExistingOutputsRequireExplicitOverwrite(t *testing.T) {
	inDir := t.TempDir()
	writeDoc(t, inDir, "A.md", fakeDoc("A", "int a;"))
	writeDoc(t, inDir, "B.md", fakeDoc("B", "int b;"))
	outDir := filepath.Join(t.TempDir(), "pdfs")

	code, _, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	require.Equal(t, 0, code, stderr)
	first := hashDir(t, outDir)

	// One output gone, one present: nothing at all is written without consent.
	require.NoError(t, os.Remove(filepath.Join(outDir, "B.pdf")))
	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "already exist")
	assert.Contains(t, stderr, "--overwrite")
	assert.NotContains(t, stdout, "converted:")
	assert.Equal(t, []string{"A.pdf"}, listDir(t, outDir), "the run is refused before anything is written")
	assert.Equal(t, first["A.pdf"], hashDir(t, outDir)["A.pdf"])

	code, stdout, stderr = cli(t, "--strip-front-matter", "--batch", "--overwrite", "--outdir", outDir, inDir)
	assert.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "converted=2")
	assert.Equal(t, []string{"A.pdf", "B.pdf"}, listDir(t, outDir))
}

func TestBatch_OverwriteNeverReplacesNonPDFFiles(t *testing.T) {
	inDir := t.TempDir()
	writeDoc(t, inDir, "A.md", fakeDoc("A", "int a;"))
	writeDoc(t, inDir, "B.md", fakeDoc("B", "int b;"))
	outDir := t.TempDir()
	writeDoc(t, outDir, "A.pdf", "I am precious, not a PDF")

	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--overwrite", "--outdir", outDir, inDir)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "failed: A.md")
	assert.Contains(t, stdout, "converted=1 skipped=0 failed=1")
	data, _ := os.ReadFile(filepath.Join(outDir, "A.pdf"))
	assert.Equal(t, "I am precious, not a PDF", string(data))
	assert.True(t, isPDF(t, filepath.Join(outDir, "B.pdf")))
}

func TestBatch_DetectsOutputNameCollisions(t *testing.T) {
	cases := map[string][2]string{
		"case":          {"Ana.md", "ana.md"},
		"extension":     {"Ana.md", "Ana.MD"},
		"normalisation": {norm.NFC.String("José.md"), norm.NFD.String("José.md")},
	}
	for name, pair := range cases {
		t.Run(name, func(t *testing.T) {
			inDir := t.TempDir()
			writeDoc(t, inDir, pair[0], fakeDoc("One", "int a;"))
			path2 := filepath.Join(inDir, pair[1])
			if err := os.WriteFile(path2, []byte(fakeDoc("Two", "int b;")), 0o644); err != nil || len(listDir(t, inDir)) < 2 {
				t.Skip("this file system folds the two names into one file, so the collision cannot occur here")
			}
			outDir := filepath.Join(t.TempDir(), "pdfs")
			code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
			assert.Equal(t, 1, code, stdout)
			assert.Contains(t, stderr, "collision")
			_, err := os.Stat(outDir)
			assert.True(t, os.IsNotExist(err), "a collision is detected before anything is created")
		})
	}
}

func TestBatch_UnwritableOutputDirectoryFailsEveryFileWithoutPanic(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions and a non-root user")
	}
	inDir := batchFixture(t)
	outDir := t.TempDir()
	require.NoError(t, os.Chmod(outDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(outDir, 0o700) })

	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	assert.Equal(t, 1, code)
	assert.Contains(t, stdout, "converted=0 skipped=1 failed=3")
	assert.Contains(t, stderr, "failed:")
	assert.Empty(t, listDir(t, outDir))
}

func TestBatch_SymlinkedMarkdownIsSkippedNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	inDir := t.TempDir()
	writeDoc(t, inDir, "Real.md", fakeDoc("Real", "int a;"))
	target := writeDoc(t, t.TempDir(), "elsewhere.md", fakeDoc("Elsewhere", "int b;"))
	require.NoError(t, os.Symlink(target, filepath.Join(inDir, "Linked.md")))

	outDir := filepath.Join(t.TempDir(), "pdfs")
	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, []string{"Real.pdf"}, listDir(t, outDir))
	assert.Contains(t, stdout, "skipped: Linked.md (not a regular file)")
}

func TestBatch_HandlesLongNamesAndDeepPaths(t *testing.T) {
	root := t.TempDir()
	deep := root
	for i := 0; i < 6; i++ {
		deep = filepath.Join(deep, strings.Repeat("dir ñ ", 8)+fmt.Sprint(i))
	}
	require.NoError(t, os.MkdirAll(deep, 0o755))
	longName := strings.Repeat("Nombre largo ", 12) + "Último.md"
	writeDoc(t, deep, longName, fakeDoc("Long Name", "int a;"))

	outDir := filepath.Join(deep, "salida con espacios")
	code, stdout, stderr := cli(t, "--strip-front-matter", "--batch", "--outdir", outDir, deep)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "converted=1")
	assert.True(t, isPDF(t, filepath.Join(outDir, strings.TrimSuffix(longName, ".md")+".pdf")))
}

func TestBatch_FontConfigAppliesToBatchToo(t *testing.T) {
	inDir := batchFixture(t)
	assets, err := filepath.Abs(filepath.Join("..", "..", "internal", "fonts", "assets", "DejaVuSans.ttf"))
	require.NoError(t, err)
	config := writeDoc(t, t.TempDir(), "fonts.toml", fmt.Sprintf("[[fonts]]\nname = \"serif\"\nregular = %q\n", assets))
	outDir := filepath.Join(t.TempDir(), "pdfs")

	code, _, stderr := cli(t, "--font-config", config, "--strip-front-matter", "--batch", "--outdir", outDir, inDir)
	assert.Equal(t, 0, code, stderr)
	assert.Len(t, listDir(t, outDir), 3)
}

// --- argument traps ---------------------------------------------------------------

func TestFlagAfterTheFileNameIsRejectedNotTakenAsTheOutputPath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // were the guard missing, flag-named outputs would land here, not in the repo
	in := writeDoc(t, dir, "doc.md", fakeDoc("Fake Author", "int x;"))
	before := listDir(t, dir)

	cases := map[string][]string{
		"strip after the file":     {in, "--strip-front-matter"},
		"single dash form":         {in, "-page-numbers"},
		"overwrite after the file": {"--strip-front-matter", in, "--overwrite"},
		"flag with value":          {in, "--font-config=fonts.toml"},
		"help after the file":      {in, "-h"},
		"batch flag after the dir": {"--strip-front-matter", "--batch", "--outdir", filepath.Join(dir, "out"), dir, "--overwrite"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := cli(t, args...)
			assert.Equal(t, 2, code, stderr)
			assert.Empty(t, stdout, "nothing may be converted")
			assert.Contains(t, stderr, "flags must come BEFORE")
			assert.Contains(t, stderr, args[len(args)-1], "the offending argument is named")
			assert.Equal(t, before, listDir(t, dir), "no PDF (and no file named after the flag) is created")
		})
	}
}

func TestFileNamesStartingWithADashRemainUsable(t *testing.T) {
	dir := t.TempDir()
	writeDoc(t, dir, "-weird.md", "# dash\n")
	t.Chdir(dir)

	code, _, stderr := cli(t, "./-weird.md")
	require.Equal(t, 0, code, stderr)
	assert.True(t, isPDF(t, filepath.Join(dir, "-weird.pdf")))

	require.NoError(t, os.Remove(filepath.Join(dir, "-weird.pdf")))
	code, _, stderr = cli(t, "--", "-weird.md")
	require.Equal(t, 0, code, "after -- a leading dash is part of the name: %s", stderr)
	assert.FileExists(t, filepath.Join(dir, "-weird.pdf"))

	code, _, stderr = cli(t, "--strip-front-matter", "--", "-weird.md", "out.pdf")
	require.Equal(t, 0, code, stderr)
	assert.FileExists(t, filepath.Join(dir, "out.pdf"))
}

func TestSecondMarkdownArgumentIsNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	a := writeDoc(t, dir, "a.md", "# A\n")
	b := writeDoc(t, dir, "b.md", "# B must survive\n")
	c := writeDoc(t, dir, "c.md", "# C must survive\n")
	before := hashDir(t, dir)

	// What `md2pdf *.md` expands to.
	for name, args := range map[string][]string{
		"two files":                 {a, b},
		"three files":               {a, b, c},
		"two files with an option":  {"--strip-front-matter", a, b},
		"upper-case extension":      {a, filepath.Join(dir, "B.MD")},
		"markdown extension":        {a, filepath.Join(dir, "out.markdown")},
		"new name that is markdown": {a, filepath.Join(dir, "fresh.md")},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := cli(t, args...)
			assert.Equal(t, 2, code, stderr)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "one file per run")
			assert.Equal(t, before, hashDir(t, dir), "no source file is modified and nothing is created")
		})
	}
}

func TestExistingNonPDFOutputIsNeverReplaced(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "doc.md", "# Doc\n")
	notes := writeDoc(t, dir, "notes.txt", "precious notes\n")

	code, stdout, stderr := cli(t, in, notes)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "not a PDF")
	data, _ := os.ReadFile(notes)
	assert.Equal(t, "precious notes\n", string(data))

	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link.pdf")
		require.NoError(t, os.Symlink(notes, link))
		code, _, stderr = cli(t, in, link)
		assert.Equal(t, 1, code, "a symlink must not redirect the write onto a non-PDF file: %s", stderr)
		data, _ = os.ReadFile(notes)
		assert.Equal(t, "precious notes\n", string(data))
	}
}

func TestExistingPDFsEmptyFilesAndDevicesCanStillBeWritten(t *testing.T) {
	dir := t.TempDir()
	in := writeDoc(t, dir, "doc.md", "# Doc\n")
	out := filepath.Join(dir, "doc.pdf")

	for i := 0; i < 2; i++ { // second run replaces the PDF created by the first
		code, _, stderr := cli(t, in, out)
		require.Equal(t, 0, code, stderr)
		assert.True(t, isPDF(t, out))
	}

	empty := writeDoc(t, dir, "empty.pdf", "")
	code, _, stderr := cli(t, in, empty)
	require.Equal(t, 0, code, "an empty placeholder file may be filled: %s", stderr)
	assert.True(t, isPDF(t, empty))

	if runtime.GOOS != "windows" {
		code, _, stderr = cli(t, in, os.DevNull)
		assert.Equal(t, 0, code, "devices such as /dev/null are not regular files and stay writable: %s", stderr)
	}
}
