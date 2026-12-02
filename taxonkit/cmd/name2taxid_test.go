package cmd

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestName2TaxidIndex exercises the CLI in separate processes so a query cannot
// reuse the builder's in-memory dictionary or accidentally share flag values.
func TestName2TaxidIndex(t *testing.T) {
	if len(os.Args) > 2 && os.Args[2] == "--" {
		RootCmd.SetArgs(os.Args[3:])
		Execute()
		os.Exit(0)
	}
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(input io.Reader, args ...string) (string, error) {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestName2TaxidIndex$", "--", "name2taxid", "--data-dir", dir, "-j", "2"}, args...)...)
		cmd.Stdin = input
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("%w: %s", err, stderr.String())
		}
		return string(out), nil
	}
	ok := func(args ...string) string {
		t.Helper()
		out, err := run(nil, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	write("nodes.dmp", "11\t|\t1\t|\tspecies\t|\n12\t|\t1\t|\tspecies\t|\n")
	names := "11\t|\tHomo sapiens\t|\t\t|\tscientific name\t|\n" +
		"11\t|\tWise human\t|\t\t|\tsynonym\t|\n" +
		"12\t|\tHomo sapiens\t|\t\t|\tscientific name\t|\n" +
		"13\t|\tLong unrelated scientific name\t|\t\t|\tscientific name\t|\n"
	write("names.dmp", names)
	write("queries", "Homo sapien\nx\tWise human\n")
	query := filepath.Join(dir, "queries")
	path := nameIndexPath(dir, false, 5)
	ok(query)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected no fuzzy index after exact lookup, got %v", err)
	}
	// The first fuzzy lookup creates the index and still returns the query results.
	out := ok("-f", "-i", "2", query)
	want := "Homo sapien\t11\nHomo sapien\t12\nx\tWise human\t11\n"
	if out != want {
		t.Fatalf("first fuzzy lookup: %q", out)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if out := ok("-f", "-i", "2", query); out != want {
		t.Fatalf("second fuzzy lookup: %q", out)
	}
	// Rebuilding processes piped names using the requested field and match mode.
	outputPath := filepath.Join(dir, "matches.tsv")
	out, err := run(strings.NewReader("x\tHomo sapien\nx\tWise human\n"), "-I", "-i", "2", "-r", "-o", outputPath)
	if err != nil || out != "" {
		t.Fatalf("update and query stdin: %q, %v", out, err)
	}
	results, err := os.ReadFile(outputPath)
	if err != nil || string(results) != "x\tHomo sapien\t\t\nx\tWise human\t11\tspecies\n" {
		t.Fatalf("exact matches after update: %q, %v", results, err)
	}
	metrics := []string{"cosine", "dice", "exact", "jaccard", "overlap"}
	before := make(map[string]string)
	for _, metric := range metrics {
		before[metric] = ok("-f", "-i", "2", "-m", metric, query)
	}
	ok("--update-index")
	for _, metric := range metrics {
		out := ok("-f", "-i", "2", "-m", metric, query)
		if out != before[metric] {
			t.Fatalf("%s: %q", metric, out)
		}
	}

	// Indexes for different name scopes and n-gram sizes can coexist.
	ok("--update-index", "-s", "-N", "3")
	out = ok("-s", "-N", "3", "-f", "-i", "2", query)
	if !strings.Contains(out, "x\tWise human\t\n") {
		t.Fatalf("scientific names: %q", out)
	}

	// A change in names invalidates the stored document IDs even at equal size.
	write("names.dmp", strings.ReplaceAll(names, "Wise human", "Kind human"))
	write("queries", "Kind human\n")
	out = ok("-f", query)
	if out != "Kind human\t11\n" {
		t.Fatalf("stale index: %q", out)
	}
	ok("--update-index")
	out = ok("-f", query)
	if out != "Kind human\t11\n" {
		t.Fatalf("rebuilt index: %q", out)
	}
	// TaxIds always come from the current names file.
	write("names.dmp", strings.ReplaceAll(strings.ReplaceAll(names, "Wise human", "Kind human"), "11\t|", "19\t|"))
	out = ok("-f", query)
	if out != "Kind human\t19\n" {
		t.Fatalf("updated TaxId: %q", out)
	}

	if _, err := run(nil, "-f", "-o", path, query); err == nil {
		t.Fatal("accepted the index as query output")
	}
	ok("-f", query)
	write(filepath.Base(path), "incomplete index")
	if _, err := run(nil, "-f", query); err == nil {
		t.Fatal("accepted a corrupt index")
	}
	write("queries", "Kind huma\n")
	out = ok("-I", "-f", query)
	if out != "Kind huma\t19\n" {
		t.Fatalf("fuzzy query after replacing corrupt index: %q", out)
	}
	ok("-f", query)

	// Multiple reader workers share the loaded postings. A short row must
	// not change which column subsequent rows read.
	write("queries", strings.Repeat("Kind human\nx\tKind human\n", 60))
	out = ok("-f", "-i", "2", query)
	if want := strings.Repeat("Kind human\t19\nx\tKind human\t19\n", 60); out != want {
		t.Fatal("concurrent queries returned different TaxIds")
	}
}
