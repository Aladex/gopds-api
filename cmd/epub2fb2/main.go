// Command epub2fb2 converts an EPUB book into one FictionBook 2.0 file and,
// on request, writes the conversion report as JSON.
//
// Usage:
//
//	epub2fb2 [--report path.json] [--source-name name] <in.epub> <out.fb2>
//
// It exits 0 when the book was converted, 1 when it was refused or could
// not be read or written, and 2 on a usage error.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopds-api/internal/epub2fb2"
)

// Exit codes.
const (
	exitOK      = 0
	exitRefused = 1
	exitUsage   = 2
)

const usage = "usage: epub2fb2 [--report path.json] [--source-name name] <in.epub> <out.fb2>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the command with its arguments and streams, for tests.
func run(args []string, _, stderr io.Writer) int {
	fs := flag.NewFlagSet("epub2fb2", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	reportPath := fs.String("report", "", "write the conversion report as JSON to this path")
	sourceName := fs.String("source-name", "", "the book's original file name, used when it has no title")
	if err := fs.Parse(args); err != nil || fs.NArg() != 2 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	in, out := fs.Arg(0), fs.Arg(1)
	if *reportPath != "" && samePath(out, *reportPath) {
		fmt.Fprintf(stderr, "epub2fb2: the report and the FB2 name the same file: %s\n", out)
		return exitUsage
	}
	name := *sourceName
	if name == "" {
		name = filepath.Base(in)
	}
	res, err := convertFile(in, name)
	if err != nil {
		fmt.Fprintf(stderr, "epub2fb2: %s: %v\n", in, err)
		return exitRefused
	}
	if err := writeAtomic(out, res.FB2); err != nil {
		fmt.Fprintf(stderr, "epub2fb2: %v\n", err)
		return exitRefused
	}
	if *reportPath != "" {
		data, err := json.MarshalIndent(res.Report, "", "  ")
		if err == nil {
			err = writeAtomic(*reportPath, append(data, '\n'))
		}
		if err != nil {
			fmt.Fprintf(stderr, "epub2fb2: report: %v\n", err)
			return exitRefused
		}
	}
	return exitOK
}

// samePath reports whether two paths name one file: the same path once
// made absolute, clean and resolved (resolvedPath), or the same existing
// file through a link or another spelling.
func samePath(a, b string) bool {
	absA, errA := resolvedPath(a)
	absB, errB := resolvedPath(b)
	if errA == nil && errB == nil && absA == absB {
		return true
	}
	stA, errA := os.Stat(a)
	stB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(stA, stB)
}

// resolvedPath is p absolute and clean, with the links in its longest
// existing leading part resolved and the part that does not exist yet
// kept as written: a file to be created in a linked directory resolves to
// the directory the link points at.
func resolvedPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	head, rest := abs, ""
	for {
		if resolved, err := filepath.EvalSymlinks(head); err == nil {
			return filepath.Join(resolved, rest), nil
		}
		parent := filepath.Dir(head)
		if parent == head {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(head), rest)
		head = parent
	}
}

// convertFile converts the EPUB at path.
func convertFile(path, sourceName string) (*epub2fb2.Result, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator names the input file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return epub2fb2.Convert(context.Background(), f, st.Size(), epub2fb2.Options{SourceName: sourceName})
}

// writeTemp writes the data to the temporary file. Tests replace it to
// fail a write before the rename.
var writeTemp = func(f *os.File, data []byte) error {
	_, err := f.Write(data)
	return err
}

// writeAtomic writes data to a temporary file in path's directory and
// renames it over path, so a reader never sees half a file.
func writeAtomic(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if werr := writeTemp(tmp, data); werr != nil {
		return errors.Join(werr, tmp.Close())
	}
	if cerr := tmp.Close(); cerr != nil {
		return cerr
	}
	return os.Rename(tmp.Name(), path)
}
