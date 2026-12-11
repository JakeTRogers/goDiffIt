package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/emirpasic/gods/v2/sets/hashset"
)

// writeTempFile creates a temporary file with the given lines and returns its path.
// The file is automatically cleaned up when the test completes.
func writeTempFile(t *testing.T, lines []string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "input.txt")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write temp file: %v", err)
	}
	return path
}

// testConfig returns a config struct for testing purposes.
func testConfig(caseSens bool, delim string, ignoreFQDN, pipeMode bool) *config {
	return &config{
		caseSensitive: caseSens,
		delimiter:     delim,
		format:        "text",
		ignoreFQDN:    ignoreFQDN,
		pipe:          pipeMode,
		output:        "",
		count:         false,
		stats:         false,
		extract:       nil,
		trimPrefix:    "",
		trimSuffix:    "",
	}
}

// captureOutput captures stdout during fn execution and returns the output.
// Note: This function is NOT safe for parallel tests that modify os.Stdout.
func captureOutput(t *testing.T, fn func()) string {
	t.Helper()

	prevStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}

	os.Stdout = w

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()

	fn()

	if err := w.Close(); err != nil {
		os.Stdout = prevStdout
		t.Fatalf("failed to close writer: %v", err)
	}
	<-done
	os.Stdout = prevStdout
	if err := r.Close(); err != nil {
		t.Fatalf("failed to close reader: %v", err)
	}

	return buf.String()
}

// runCLIWithArgs executes a fresh command instance with the given arguments.
// Uses a temp file to capture output for parallel-safe testing.
// Returns the command output and any error (DiffFoundError is not treated as failure).
func runCLIWithArgs(t *testing.T, args []string) (string, error) {
	t.Helper()

	// Use a temp file for output to avoid stdout conflicts in parallel tests
	tmpDir := t.TempDir()
	outFile := filepath.Join(tmpDir, "output.txt")

	// Insert --output flag at the beginning of args
	argsWithOutput := append([]string{"--output", outFile}, args...)

	cmd := newRootCmd()
	cmd.SetArgs(argsWithOutput)

	err := cmd.Execute()
	if err != nil {
		if _, ok := err.(DiffFoundError); !ok {
			// Return the error for tests that expect errors
			return "", err
		}
	}

	// Read the output file
	content, readErr := os.ReadFile(outFile)
	if readErr != nil {
		// If file doesn't exist, return empty (may be expected for some tests)
		if os.IsNotExist(readErr) {
			return "", err
		}
		t.Fatalf("failed to read output file: %v", readErr)
	}

	return string(content), err
}

// runCLIExpectError executes a fresh command and returns the error.
func runCLIExpectError(t *testing.T, args []string) error {
	t.Helper()

	cmd := newRootCmd()
	cmd.SetArgs(args)

	return cmd.Execute()
}

// assertDiffFound checks that err reports a non-empty Result (exit 1).
func assertDiffFound(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, DiffFoundError{}) {
		t.Errorf("got error %v, want DiffFoundError (exit 1)", err)
	}
}

// makeSet creates a hashset from the given string values.
func makeSet(values ...string) *hashset.Set[string] {
	return hashset.New(values...)
}

// makeResults creates a results struct for testing set operations.
func makeResults(setA, setB []string) results {
	return results{
		fileSetA: fileSet{path: "A", set: makeSet(setA...)},
		fileSetB: fileSet{path: "B", set: makeSet(setB...)},
		diffAB:   hashset.New[string](),
		diffBA:   hashset.New[string](),
	}
}

// makeResultsWithOp creates a results struct with the specified operation applied.
// This mirrors the inline set operations in RunE.
func makeResultsWithOp(setA, setB []string, op string, pipeMode bool) results {
	r := makeResults(setA, setB)
	r.operation = op
	switch op {
	case "intersection":
		r.diffAB = r.fileSetA.set.Intersection(r.fileSetB.set)
	case "union":
		r.diffAB = r.fileSetA.set.Union(r.fileSetB.set)
	case "symmetric-difference":
		r.diffAB = r.fileSetA.set.Difference(r.fileSetB.set).Union(r.fileSetB.set.Difference(r.fileSetA.set))
	case "difference":
		r.diffAB = r.fileSetA.set.Difference(r.fileSetB.set)
		if !pipeMode {
			r.diffBA = r.fileSetB.set.Difference(r.fileSetA.set)
		}
	}
	return r
}

// assertStringSlice compares two string slices and fails if they differ.
func assertStringSlice(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// --- fileToSet tests ---

func TestFileToSet(t *testing.T) {
	t.Parallel()

	t.Run("normalization", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(false, ",", true, false)
		path := writeTempFile(t, []string{
			" host01.example.com , web",
			"HOST02.example.com,db",
			"",
			"host01.example.com , duplicate",
			"host03.example.com",
		})

		set, err := fileToSet(path, cfg)
		if err != nil {
			t.Fatalf("fileToSet returned error: %v", err)
		}

		got := toSortedSlice(set)
		want := []string{"host01", "host02", "host03"}
		assertStringSlice(t, got, want)
	})

	t.Run("case-sensitive", func(t *testing.T) {
		t.Parallel()
		lines := []string{"Alpha", "alpha", "ALPHA"}
		path := writeTempFile(t, lines)
		cfg := testConfig(true, ",", false, false)

		set, err := fileToSet(path, cfg)
		if err != nil {
			t.Fatalf("fileToSet returned error: %v", err)
		}
		if set.Size() != len(lines) {
			t.Fatalf("expected %d unique entries, got %d", len(lines), set.Size())
		}
	})

	t.Run("case-insensitive", func(t *testing.T) {
		t.Parallel()
		path := writeTempFile(t, []string{"Alpha", "alpha", "ALPHA"})
		cfg := testConfig(false, ",", false, false)

		set, err := fileToSet(path, cfg)
		if err != nil {
			t.Fatalf("fileToSet returned error: %v", err)
		}
		if set.Size() != 1 {
			t.Fatalf("expected 1 unique entry when case-insensitive, got %d", set.Size())
		}
		if !set.Contains("alpha") {
			t.Errorf("expected normalized value 'alpha' to be present")
		}
	})

	t.Run("empty-file", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(false, ",", false, false)
		path := writeTempFile(t, []string{})

		set, err := fileToSet(path, cfg)
		if err != nil {
			t.Fatalf("fileToSet returned error on empty file: %v", err)
		}
		if set.Size() != 0 {
			t.Errorf("expected empty set for empty file, got size %d", set.Size())
		}
	})

	t.Run("nonexistent-file", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(false, ",", false, false)

		_, err := fileToSet("/nonexistent/path/to/file.txt", cfg)
		if err == nil {
			t.Fatalf("expected error for nonexistent file, got nil")
		}
		if !strings.Contains(err.Error(), "file does not exist") {
			t.Errorf("expected 'file does not exist' error, got: %v", err)
		}
	})

	t.Run("unreadable-file", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(false, ",", false, false)

		// Create a file with no read permissions
		dir := t.TempDir()
		path := filepath.Join(dir, "unreadable.txt")
		if err := os.WriteFile(path, []byte("test"), 0o000); err != nil {
			t.Fatalf("failed to create test file: %v", err)
		}
		t.Cleanup(func() {
			// Restore permissions so cleanup can delete the file
			_ = os.Chmod(path, 0o644)
		})

		_, err := fileToSet(path, cfg)
		if err == nil {
			t.Fatalf("expected error for unreadable file, got nil")
		}
		if !strings.Contains(err.Error(), "failed to open file") {
			t.Errorf("expected 'failed to open file' error, got: %v", err)
		}
	})

	t.Run("whitespace-only", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(false, ",", false, false)
		path := writeTempFile(t, []string{"   ", "\t\t", "", "  \n  "})

		set, err := fileToSet(path, cfg)
		if err != nil {
			t.Fatalf("fileToSet returned error: %v", err)
		}
		if set.Size() != 0 {
			t.Errorf("expected empty set for whitespace-only file, got size %d", set.Size())
		}
	})
}

func TestFileToSetStdin(t *testing.T) {
	// Cannot run in parallel: modifies os.Stdin

	cfg := testConfig(false, ",", false, false)

	// Create a pipe to simulate stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}

	// Write test data to the pipe
	go func() {
		defer func() {
			if err := w.Close(); err != nil {
				t.Logf("failed to close write pipe: %v", err)
			}
		}()
		_, _ = w.WriteString("alpha\nbeta\ngamma\n")
	}()

	// Replace stdin temporarily
	oldStdin := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = oldStdin
		if err := r.Close(); err != nil {
			t.Logf("failed to close read pipe: %v", err)
		}
	}()

	set, err := fileToSet("-", cfg)
	if err != nil {
		t.Fatalf("fileToSet with stdin returned error: %v", err)
	}

	got := toSortedSlice(set)
	want := []string{"alpha", "beta", "gamma"}
	assertStringSlice(t, got, want)
}

func TestFileToSetDelimiters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		lines      []string
		delimiter  string
		ignoreFQDN bool
		caseSens   bool
		expected   []string
	}{
		{
			name:       "csv-basic",
			lines:      []string{"host1,web", "host2,db"},
			delimiter:  ",",
			ignoreFQDN: false,
			caseSens:   false,
			expected:   []string{"host1", "host2"},
		},
		{
			name:       "pipe-delimited",
			lines:      []string{"host1|web", "host2|db"},
			delimiter:  "|",
			ignoreFQDN: false,
			caseSens:   false,
			expected:   []string{"host1", "host2"},
		},
		{
			name:       "fqdn-strip",
			lines:      []string{"host1.example.com", "host2.example.com"},
			delimiter:  ",",
			ignoreFQDN: true,
			caseSens:   false,
			expected:   []string{"host1", "host2"},
		},
		{
			name:       "tab-delimited",
			lines:      []string{"host1\tweb", "host2\tdb"},
			delimiter:  "\t",
			ignoreFQDN: false,
			caseSens:   false,
			expected:   []string{"host1", "host2"},
		},
		{
			name:       "csv-with-fqdn",
			lines:      []string{"host1.corp.net,web", "host2.corp.net,db"},
			delimiter:  ",",
			ignoreFQDN: true,
			caseSens:   false,
			expected:   []string{"host1", "host2"},
		},
		{
			name:       "case-sensitive-unique",
			lines:      []string{"Host1", "host1", "HOST1"},
			delimiter:  ",",
			ignoreFQDN: false,
			caseSens:   true,
			expected:   []string{"HOST1", "Host1", "host1"},
		},
		{
			name:       "unicode-hostnames",
			lines:      []string{"服务器1,web", "сервер2,db"},
			delimiter:  ",",
			ignoreFQDN: false,
			caseSens:   false,
			expected:   []string{"сервер2", "服务器1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(tt.caseSens, tt.delimiter, tt.ignoreFQDN, false)
			path := writeTempFile(t, tt.lines)

			set, err := fileToSet(path, cfg)
			if err != nil {
				t.Fatalf("fileToSet returned error: %v", err)
			}

			got := toSortedSlice(set)
			if !slices.Equal(got, tt.expected) {
				t.Errorf("got %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestFileToSetExtract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		lines    []string
		pattern  string
		expected []string
	}{
		{
			name:     "simple-match",
			lines:    []string{"host1", "host2", "host3"},
			pattern:  `host\d`,
			expected: []string{"host1", "host2", "host3"},
		},
		{
			name:     "capture-group",
			lines:    []string{"id=123", "id=456", "id=789"},
			pattern:  `id=(\d+)`,
			expected: []string{"123", "456", "789"},
		},
		{
			name:     "extract-hostname-from-url",
			lines:    []string{"https://foo.example.com/path", "https://bar.example.com/api"},
			pattern:  `https://([^/]+)`,
			expected: []string{"bar.example.com", "foo.example.com"},
		},
		{
			name:     "skip-non-matching",
			lines:    []string{"match123", "nomatch", "match456"},
			pattern:  `match(\d+)`,
			expected: []string{"123", "456"},
		},
		{
			name:     "full-match-no-capture",
			lines:    []string{"error: something failed", "error: another issue"},
			pattern:  `error: .*`,
			expected: []string{"error: another issue", "error: something failed"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(false, ",", false, false)
			cfg.extract = regexp.MustCompile(tt.pattern)
			path := writeTempFile(t, tt.lines)

			set, err := fileToSet(path, cfg)
			if err != nil {
				t.Fatalf("fileToSet returned error: %v", err)
			}

			got := toSortedSlice(set)
			if !slices.Equal(got, tt.expected) {
				t.Errorf("got %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestFileToSetTrimPatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		lines      []string
		trimPrefix string
		trimSuffix string
		expected   []string
	}{
		{
			name:       "trim-prefix",
			lines:      []string{"prefix_alpha", "prefix_beta", "prefix_gamma"},
			trimPrefix: "prefix_",
			trimSuffix: "",
			expected:   []string{"alpha", "beta", "gamma"},
		},
		{
			name:       "trim-suffix",
			lines:      []string{"alpha_suffix", "beta_suffix", "gamma_suffix"},
			trimPrefix: "",
			trimSuffix: "_suffix",
			expected:   []string{"alpha", "beta", "gamma"},
		},
		{
			name:       "trim-both",
			lines:      []string{"[host1]", "[host2]", "[host3]"},
			trimPrefix: "[",
			trimSuffix: "]",
			expected:   []string{"host1", "host2", "host3"},
		},
		{
			name:       "no-match-prefix",
			lines:      []string{"alpha", "beta", "prefix_gamma"},
			trimPrefix: "prefix_",
			trimSuffix: "",
			expected:   []string{"alpha", "beta", "gamma"},
		},
		{
			name:       "empty-after-trim",
			lines:      []string{"prefix_", "prefix_alpha"},
			trimPrefix: "prefix_",
			trimSuffix: "",
			expected:   []string{"alpha"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(false, ",", false, false)
			cfg.trimPrefix = tt.trimPrefix
			cfg.trimSuffix = tt.trimSuffix
			path := writeTempFile(t, tt.lines)

			set, err := fileToSet(path, cfg)
			if err != nil {
				t.Fatalf("fileToSet returned error: %v", err)
			}

			got := toSortedSlice(set)
			if !slices.Equal(got, tt.expected) {
				t.Errorf("got %v, want %v", got, tt.expected)
			}
		})
	}
}

// --- Set operation tests ---
// Note: Set operations are now inlined in RunE and tested via CLI integration tests.
// These tests verify the hasDifferences helper and edge cases.

func TestResultsHasDifferences(t *testing.T) {
	t.Parallel()

	t.Run("diffAB-has-elements", func(t *testing.T) {
		t.Parallel()
		r := makeResults([]string{"a", "b"}, []string{"b", "c"})
		r.operation = "difference"
		r.diffAB = r.fileSetA.set.Difference(r.fileSetB.set)
		r.diffBA = r.fileSetB.set.Difference(r.fileSetA.set)

		if !r.hasDifferences() {
			t.Error("expected hasDifferences to return true when diffAB has elements")
		}
	})

	t.Run("identical-sets-no-differences", func(t *testing.T) {
		t.Parallel()
		r := makeResults([]string{"a", "b"}, []string{"a", "b"})
		r.operation = "difference"
		r.diffAB = r.fileSetA.set.Difference(r.fileSetB.set)
		r.diffBA = r.fileSetB.set.Difference(r.fileSetA.set)

		if r.hasDifferences() {
			t.Error("expected hasDifferences to return false for identical sets")
		}
	})

	t.Run("intersection-with-results", func(t *testing.T) {
		t.Parallel()
		r := makeResults([]string{"a", "b"}, []string{"b", "c"})
		r.operation = "intersection"
		r.diffAB = r.fileSetA.set.Intersection(r.fileSetB.set)

		if !r.hasDifferences() {
			t.Error("expected hasDifferences to return true when diffAB has elements")
		}
	})

	t.Run("intersection-empty", func(t *testing.T) {
		t.Parallel()
		r := makeResults([]string{"a", "b"}, []string{"c", "d"})
		r.operation = "intersection"
		r.diffAB = r.fileSetA.set.Intersection(r.fileSetB.set)

		if r.hasDifferences() {
			t.Error("expected hasDifferences to return false for empty intersection")
		}
	})

	t.Run("difference-only-in-B", func(t *testing.T) {
		t.Parallel()
		r := makeResults([]string{"a"}, []string{"a", "b"})
		r.operation = "difference"
		r.diffAB = r.fileSetA.set.Difference(r.fileSetB.set)
		r.diffBA = r.fileSetB.set.Difference(r.fileSetA.set)

		// diffAB is empty but diffBA has "b"
		if !r.hasDifferences() {
			t.Error("expected hasDifferences to return true when diffBA has elements")
		}
	})
}

func TestDiffFoundError(t *testing.T) {
	t.Parallel()
	err := DiffFoundError{}
	if err.Error() != "differences found" {
		t.Errorf("expected 'differences found', got %q", err.Error())
	}
}

// --- printSet tests ---

func TestPrintSetOperations(t *testing.T) {
	// Cannot run in parallel: captureOutput modifies global os.Stdout

	tests := []struct {
		name      string
		operation string
		pipe      bool
		diffAB    []string
		diffBA    []string
		want      string
	}{
		{
			name:      "difference-full",
			operation: "difference",
			pipe:      false,
			diffAB:    []string{"alpha", "beta"},
			diffBA:    []string{"gamma"},
			want:      "Difference of A - B:\nalpha\nbeta\n\nDifference of B - A:\ngamma\n",
		},
		{
			name:      "difference-pipe",
			operation: "difference",
			pipe:      true,
			diffAB:    []string{"alpha", "beta"},
			diffBA:    []string{"gamma"},
			want:      "alpha\nbeta\n",
		},
		{
			name:      "union-full",
			operation: "union",
			pipe:      false,
			diffAB:    []string{"alpha", "beta", "gamma"},
			want:      "Union of A and B:\nalpha\nbeta\ngamma\n",
		},
		{
			name:      "union-pipe",
			operation: "union",
			pipe:      true,
			diffAB:    []string{"item1", "item2"},
			want:      "item1\nitem2\n",
		},
		{
			name:      "intersection-full",
			operation: "intersection",
			pipe:      false,
			diffAB:    []string{"shared"},
			want:      "Intersection of A and B:\nshared\n",
		},
		{
			name:      "intersection-pipe",
			operation: "intersection",
			pipe:      true,
			diffAB:    []string{"shared"},
			want:      "shared\n",
		},
		{
			name:      "symmetric-difference-full",
			operation: "symmetric-difference",
			pipe:      false,
			diffAB:    []string{"alpha", "delta"},
			want:      "Symmetric difference of A and B:\nalpha\ndelta\n",
		},
		{
			name:      "symmetric-difference-pipe",
			operation: "symmetric-difference",
			pipe:      true,
			diffAB:    []string{"alpha", "delta"},
			want:      "alpha\ndelta\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig(false, ",", false, tt.pipe)

			r := results{
				fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
				fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
				diffAB:    makeSet(tt.diffAB...),
				diffBA:    makeSet(tt.diffBA...),
				operation: tt.operation,
			}

			output := captureOutput(t, func() {
				if err := r.printSet(cfg); err != nil {
					t.Fatalf("printSet returned error: %v", err)
				}
			})

			if output != tt.want {
				t.Errorf("got:\n%q\nwant:\n%q", output, tt.want)
			}
		})
	}
}

func TestPrintSetInvalidOperation(t *testing.T) {
	t.Parallel()
	cfg := testConfig(false, ",", false, false)
	r := results{
		fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
		fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
		diffAB:    hashset.New[string](),
		diffBA:    hashset.New[string](),
		operation: "bogus",
	}
	if err := r.printSet(cfg); err == nil {
		t.Fatal("expected error for invalid operation, got nil")
	}
}

func TestPrintSetOutputFile(t *testing.T) {
	t.Parallel()

	t.Run("write-to-file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		outPath := filepath.Join(dir, "output.txt")

		cfg := testConfig(false, ",", false, false)
		cfg.output = outPath

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("alpha", "beta"),
			diffBA:    hashset.New[string](),
			operation: "union",
		}

		if err := r.printSet(cfg); err != nil {
			t.Fatalf("printSet returned error: %v", err)
		}

		content, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("failed to read output file: %v", err)
		}

		got := string(content)
		want := "Union of A and B:\nalpha\nbeta\n"
		if got != want {
			t.Errorf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("pipe-mode-to-file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		outPath := filepath.Join(dir, "output.txt")

		cfg := testConfig(false, ",", false, true)
		cfg.output = outPath

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("item1", "item2"),
			diffBA:    hashset.New[string](),
			operation: "intersection",
		}

		if err := r.printSet(cfg); err != nil {
			t.Fatalf("printSet returned error: %v", err)
		}

		content, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("failed to read output file: %v", err)
		}

		got := string(content)
		want := "item1\nitem2\n"
		if got != want {
			t.Errorf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("invalid-path", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(false, ",", false, false)
		cfg.output = "/nonexistent/directory/output.txt"

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("test"),
			diffBA:    hashset.New[string](),
			operation: "union",
		}

		if err := r.printSet(cfg); err == nil {
			t.Fatal("expected error for invalid output path, got nil")
		}
	})
}

func TestPrintSetCountMode(t *testing.T) {
	// Cannot run in parallel: captureOutput modifies global os.Stdout

	t.Run("difference", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.count = true

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("alpha", "beta", "gamma"),
			diffBA:    makeSet("delta", "epsilon"),
			operation: "difference",
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		want := "A-B: 3\nB-A: 2\n"
		if output != want {
			t.Errorf("got:\n%q\nwant:\n%q", output, want)
		}
	})

	t.Run("union", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.count = true

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("a", "b", "c", "d", "e"),
			diffBA:    hashset.New[string](),
			operation: "union",
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		want := "5\n"
		if output != want {
			t.Errorf("got:\n%q\nwant:\n%q", output, want)
		}
	})

	t.Run("intersection", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.count = true

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("shared1", "shared2"),
			diffBA:    hashset.New[string](),
			operation: "intersection",
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		want := "2\n"
		if output != want {
			t.Errorf("got:\n%q\nwant:\n%q", output, want)
		}
	})

	t.Run("symmetric-difference", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.count = true

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    makeSet("unique1", "unique2", "unique3"),
			diffBA:    hashset.New[string](),
			operation: "symmetric-difference",
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		want := "3\n"
		if output != want {
			t.Errorf("got:\n%q\nwant:\n%q", output, want)
		}
	})

	t.Run("empty-result", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.count = true

		r := results{
			fileSetA:  fileSet{path: "A", set: hashset.New[string]()},
			fileSetB:  fileSet{path: "B", set: hashset.New[string]()},
			diffAB:    hashset.New[string](),
			diffBA:    hashset.New[string](),
			operation: "intersection",
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		want := "0\n"
		if output != want {
			t.Errorf("got:\n%q\nwant:\n%q", output, want)
		}
	})
}

func TestPrintSetStatsMode(t *testing.T) {
	// Cannot run in parallel: captureOutput modifies global os.Stdout

	t.Run("basic-stats", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.stats = true

		// Create sets where A has 5 elements, B has 4, with 3 overlapping
		setA := makeSet("a", "b", "c", "d", "e")
		setB := makeSet("b", "c", "d", "f")

		r := results{
			fileSetA: fileSet{path: "A", set: setA},
			fileSetB: fileSet{path: "B", set: setB},
			diffAB:   hashset.New[string](),
			diffBA:   hashset.New[string](),
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		// Check for expected output
		if !strings.Contains(output, "File A: 5 unique lines") {
			t.Errorf("expected 'File A: 5 unique lines', got: %q", output)
		}
		if !strings.Contains(output, "File B: 4 unique lines") {
			t.Errorf("expected 'File B: 4 unique lines', got: %q", output)
		}
		if !strings.Contains(output, "Overlap: 3") {
			t.Errorf("expected 'Overlap: 3', got: %q", output)
		}
		if !strings.Contains(output, "60.0% of A") {
			t.Errorf("expected '60.0%% of A', got: %q", output)
		}
		if !strings.Contains(output, "75.0% of B") {
			t.Errorf("expected '75.0%% of B', got: %q", output)
		}
		if !strings.Contains(output, "Only in A: 2") {
			t.Errorf("expected 'Only in A: 2', got: %q", output)
		}
		if !strings.Contains(output, "Only in B: 1") {
			t.Errorf("expected 'Only in B: 1', got: %q", output)
		}
	})

	t.Run("no-overlap", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.stats = true

		setA := makeSet("a", "b")
		setB := makeSet("c", "d")

		r := results{
			fileSetA: fileSet{path: "A", set: setA},
			fileSetB: fileSet{path: "B", set: setB},
			diffAB:   hashset.New[string](),
			diffBA:   hashset.New[string](),
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, "Overlap: 0 (0.0% of A, 0.0% of B)") {
			t.Errorf("expected no overlap with percentages, got: %q", output)
		}
		if !strings.Contains(output, "Only in A: 2") {
			t.Errorf("expected 'Only in A: 2', got: %q", output)
		}
		if !strings.Contains(output, "Only in B: 2") {
			t.Errorf("expected 'Only in B: 2', got: %q", output)
		}
	})

	t.Run("complete-overlap", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.stats = true

		setA := makeSet("a", "b", "c")
		setB := makeSet("a", "b", "c")

		r := results{
			fileSetA: fileSet{path: "A", set: setA},
			fileSetB: fileSet{path: "B", set: setB},
			diffAB:   hashset.New[string](),
			diffBA:   hashset.New[string](),
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, "Overlap: 3 (100.0% of A, 100.0% of B)") {
			t.Errorf("expected complete overlap, got: %q", output)
		}
		if !strings.Contains(output, "Only in A: 0") {
			t.Errorf("expected 'Only in A: 0', got: %q", output)
		}
		if !strings.Contains(output, "Only in B: 0") {
			t.Errorf("expected 'Only in B: 0', got: %q", output)
		}
	})

	t.Run("empty-files", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.stats = true

		setA := hashset.New[string]()
		setB := hashset.New[string]()

		r := results{
			fileSetA: fileSet{path: "A", set: setA},
			fileSetB: fileSet{path: "B", set: setB},
			diffAB:   hashset.New[string](),
			diffBA:   hashset.New[string](),
		}

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, "File A: 0 unique lines") {
			t.Errorf("expected 'File A: 0 unique lines', got: %q", output)
		}
		if !strings.Contains(output, "File B: 0 unique lines") {
			t.Errorf("expected 'File B: 0 unique lines', got: %q", output)
		}
		if !strings.Contains(output, "Overlap: 0") {
			t.Errorf("expected 'Overlap: 0', got: %q", output)
		}
	})
}

func TestPrintSetJSONFormat(t *testing.T) {
	t.Run("intersection-json", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "json"

		r := makeResultsWithOp([]string{"a", "b", "c"}, []string{"b", "c", "d"}, "intersection", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, `"operation": "intersection"`) {
			t.Errorf("expected operation field in JSON, got: %q", output)
		}
		if !strings.Contains(output, `"b"`) || !strings.Contains(output, `"c"`) {
			t.Errorf("expected b and c in results, got: %q", output)
		}
	})

	t.Run("difference-json", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "json"

		r := makeResultsWithOp([]string{"a", "b", "c"}, []string{"b", "c", "d"}, "difference", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, `"operation": "difference"`) {
			t.Errorf("expected operation field in JSON, got: %q", output)
		}
		if !strings.Contains(output, `"A-B"`) || !strings.Contains(output, `"B-A"`) {
			t.Errorf("expected A-B and B-A keys in JSON, got: %q", output)
		}
	})

	t.Run("union-json", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "json"

		r := makeResultsWithOp([]string{"a", "b"}, []string{"b", "c"}, "union", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, `"operation": "union"`) {
			t.Errorf("expected operation field in JSON, got: %q", output)
		}
		if !strings.Contains(output, `"union"`) {
			t.Errorf("expected union key in results, got: %q", output)
		}
	})

	t.Run("symmetric-difference-json", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "json"

		r := makeResultsWithOp([]string{"a", "b"}, []string{"b", "c"}, "symmetric-difference", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, `"operation": "symmetric-difference"`) {
			t.Errorf("expected operation field in JSON, got: %q", output)
		}
	})
}

func TestPrintSetCSVFormat(t *testing.T) {
	t.Run("union-csv", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "csv"

		r := makeResultsWithOp([]string{"a", "b"}, []string{"b", "c"}, "union", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		lines := strings.Split(strings.TrimSpace(output), "\n")
		if lines[0] != "value" {
			t.Errorf("expected CSV header 'value', got: %q", lines[0])
		}
		// Should have a, b, c
		if len(lines) != 4 {
			t.Errorf("expected 4 lines (header + 3 values), got %d", len(lines))
		}
	})

	t.Run("difference-csv", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "csv"

		r := makeResultsWithOp([]string{"a", "b", "c"}, []string{"b", "c", "d"}, "difference", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, "set,value") {
			t.Errorf("expected CSV header 'set,value', got: %q", output)
		}
		if !strings.Contains(output, "A-B,a") {
			t.Errorf("expected 'A-B,a' in CSV, got: %q", output)
		}
		if !strings.Contains(output, "B-A,d") {
			t.Errorf("expected 'B-A,d' in CSV, got: %q", output)
		}
	})

	t.Run("intersection-csv", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "csv"

		r := makeResultsWithOp([]string{"a", "b", "c"}, []string{"b", "c", "d"}, "intersection", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		if !strings.Contains(output, "value") {
			t.Errorf("expected CSV header 'value', got: %q", output)
		}
		if !strings.Contains(output, "b") || !strings.Contains(output, "c") {
			t.Errorf("expected 'b' and 'c' in CSV, got: %q", output)
		}
	})

	t.Run("symmetric-difference-csv", func(t *testing.T) {
		cfg := testConfig(false, ",", false, false)
		cfg.format = "csv"

		r := makeResultsWithOp([]string{"a", "b"}, []string{"b", "c"}, "symmetric-difference", false)

		output := captureOutput(t, func() {
			if err := r.printSet(cfg); err != nil {
				t.Fatalf("printSet returned error: %v", err)
			}
		})

		lines := strings.Split(strings.TrimSpace(output), "\n")
		if lines[0] != "value" {
			t.Errorf("expected CSV header 'value', got: %q", lines[0])
		}
	})
}

// --- toSortedSlice tests ---

func TestToSortedSlice(t *testing.T) {
	t.Parallel()
	hs := hashset.New[string]()
	hs.Add("zebra")
	hs.Add("apple")
	hs.Add("mango")

	got := toSortedSlice(hs)
	want := []string{"apple", "mango", "zebra"}
	assertStringSlice(t, got, want)
}

func TestToSortedSliceEmpty(t *testing.T) {
	t.Parallel()
	hs := hashset.New[string]()
	got := toSortedSlice(hs)
	if len(got) != 0 {
		t.Errorf("expected empty slice, got %v", got)
	}
}

// --- CLI integration tests ---
// These tests now use newRootCmd() for isolation and can run in parallel.

func TestCLIIntegration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		fileA    []string
		fileB    []string
		contains []string
		excludes []string
		exact    []string
	}{
		{
			name:     "difference-pipe",
			args:     []string{"--pipe"},
			fileA:    []string{"alpha", "beta", "gamma"},
			fileB:    []string{"beta", "gamma", "delta"},
			contains: []string{"alpha"},
			excludes: []string{"delta"},
		},
		{
			name:  "union-pipe",
			args:  []string{"--union", "--pipe"},
			fileA: []string{"alpha", "beta"},
			fileB: []string{"beta", "gamma"},
			exact: []string{"alpha", "beta", "gamma"},
		},
		{
			name:  "intersection-pipe",
			args:  []string{"--intersection", "--pipe"},
			fileA: []string{"alpha", "beta", "gamma"},
			fileB: []string{"beta", "gamma", "delta"},
			exact: []string{"beta", "gamma"},
		},
		{
			name:     "ignore-fqdn",
			args:     []string{"--ignore-fqdn", "--pipe"},
			fileA:    []string{"host1.example.com", "host2.example.com"},
			fileB:    []string{"host2", "host3"},
			contains: []string{"host1"},
			excludes: []string{"host1.example.com"},
		},
		{
			name:  "case-sensitive",
			args:  []string{"--case-sensitive", "--pipe"},
			fileA: []string{"Alpha", "beta"},
			fileB: []string{"alpha", "beta"},
			exact: []string{"Alpha"},
		},
		{
			name:  "custom-delimiter",
			args:  []string{"--delimiter", "|", "--pipe"},
			fileA: []string{"host1|web", "host2|db"},
			fileB: []string{"host2", "host3"},
			exact: []string{"host1"},
		},
		{
			name:  "symmetric-difference-pipe",
			args:  []string{"--symmetric-difference", "--pipe"},
			fileA: []string{"alpha", "beta", "gamma"},
			fileB: []string{"beta", "gamma", "delta"},
			exact: []string{"alpha", "delta"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pathA := writeTempFile(t, tt.fileA)
			pathB := writeTempFile(t, tt.fileB)

			args := append(tt.args, pathA, pathB)
			output, _ := runCLIWithArgs(t, args)

			for _, want := range tt.contains {
				if !strings.Contains(output, want) {
					t.Errorf("expected output to contain %q, got:\n%s", want, output)
				}
			}

			for _, exclude := range tt.excludes {
				if strings.Contains(output, exclude) {
					t.Errorf("expected output to NOT contain %q, but got:\n%s", exclude, output)
				}
			}

			if len(tt.exact) > 0 {
				lines := strings.Split(strings.TrimSpace(output), "\n")
				slices.Sort(lines)
				want := make([]string, len(tt.exact))
				copy(want, tt.exact)
				slices.Sort(want)
				assertStringSlice(t, lines, want)
			}
		})
	}
}

func TestCLIOutputFile(t *testing.T) {
	t.Parallel()

	fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
	fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})
	outPath := filepath.Join(t.TempDir(), "result.txt")

	// Test --output flag directly without using runCLIWithArgs (which adds its own --output)
	cmd := newRootCmd()
	cmd.SetArgs([]string{"--union", "--pipe", "--output", outPath, fileA, fileB})

	err := cmd.Execute()
	if err != nil {
		if _, ok := err.(DiffFoundError); !ok {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	// Check file was created and contains expected content
	content, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("failed to read output file: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	slices.Sort(lines)
	want := []string{"alpha", "beta", "delta", "gamma"}
	assertStringSlice(t, lines, want)
}

func TestCLICountMode(t *testing.T) {
	t.Parallel()

	t.Run("difference", func(t *testing.T) {
		t.Parallel()

		fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
		fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})

		args := []string{"--count", fileA, fileB}
		output, _ := runCLIWithArgs(t, args)

		if !strings.Contains(output, "A-B: 1") {
			t.Errorf("expected 'A-B: 1', got: %q", output)
		}
		if !strings.Contains(output, "B-A: 1") {
			t.Errorf("expected 'B-A: 1', got: %q", output)
		}
	})

	t.Run("union", func(t *testing.T) {
		t.Parallel()

		fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
		fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})

		args := []string{"--union", "--count", fileA, fileB}
		output, _ := runCLIWithArgs(t, args)

		if strings.TrimSpace(output) != "4" {
			t.Errorf("expected '4', got: %q", output)
		}
	})

	t.Run("intersection", func(t *testing.T) {
		t.Parallel()

		fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
		fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})

		args := []string{"--intersection", "--count", fileA, fileB}
		output, _ := runCLIWithArgs(t, args)

		if strings.TrimSpace(output) != "2" {
			t.Errorf("expected '2', got: %q", output)
		}
	})
}

func TestCLIStatsMode(t *testing.T) {
	t.Parallel()

	// Create test files: A has 3 elements, B has 3 elements, 2 overlapping
	fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
	fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})

	args := []string{"--stats", fileA, fileB}
	output, _ := runCLIWithArgs(t, args)

	// Verify expected statistics
	if !strings.Contains(output, "File A: 3 unique lines") {
		t.Errorf("expected 'File A: 3 unique lines', got: %q", output)
	}
	if !strings.Contains(output, "File B: 3 unique lines") {
		t.Errorf("expected 'File B: 3 unique lines', got: %q", output)
	}
	if !strings.Contains(output, "Overlap: 2") {
		t.Errorf("expected 'Overlap: 2', got: %q", output)
	}
	if !strings.Contains(output, "66.7% of A") {
		t.Errorf("expected '66.7%% of A', got: %q", output)
	}
	if !strings.Contains(output, "66.7% of B") {
		t.Errorf("expected '66.7%% of B', got: %q", output)
	}
	if !strings.Contains(output, "Only in A: 1") {
		t.Errorf("expected 'Only in A: 1', got: %q", output)
	}
	if !strings.Contains(output, "Only in B: 1") {
		t.Errorf("expected 'Only in B: 1', got: %q", output)
	}
}

func TestCLIExtractMode(t *testing.T) {
	t.Parallel()

	// Create test files with extractable data
	fileA := writeTempFile(t, []string{"id=123", "id=456", "id=789"})
	fileB := writeTempFile(t, []string{"id=456", "id=789", "id=999"})

	args := []string{"--extract", `id=(\d+)`, "-p", fileA, fileB}
	output, _ := runCLIWithArgs(t, args)

	// Should show "123" (extracted from id=123, only in A)
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 1 || lines[0] != "123" {
		t.Errorf("expected single line '123', got: %q", output)
	}
}

func TestCLIExtractInvalidRegex(t *testing.T) {
	t.Parallel()

	fileA := writeTempFile(t, []string{"test"})
	fileB := writeTempFile(t, []string{"test"})

	// Invalid regex pattern (unclosed bracket)
	args := []string{"--extract", "[invalid", fileA, fileB}
	err := runCLIExpectError(t, args)

	if err == nil {
		t.Error("expected error for invalid regex, got nil")
	}
	if !strings.Contains(err.Error(), "invalid extract regex") {
		t.Errorf("expected 'invalid extract regex' error, got: %v", err)
	}
}

func TestCLIExtractInvalidRegexQuotesOnlyUserPattern(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"case folding", []string{"--extract", "("}, "invalid extract regex: error parsing regexp: missing closing ): `(`"},
		{"case folding with the user's own inline flag", []string{"--extract", "(?i)("}, "invalid extract regex: error parsing regexp: missing closing ): `(?i)(`"},
		{"case sensitive", []string{"-c", "--extract", "("}, "invalid extract regex: error parsing regexp: missing closing ): `(`"},
		{"case sensitive with the user's own inline flag", []string{"-c", "--extract", "(?i)("}, "invalid extract regex: error parsing regexp: missing closing ): `(?i)(`"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fileA := writeTempFile(t, []string{"test"})
			fileB := writeTempFile(t, []string{"test"})

			err := runCLIExpectError(t, append(tt.args, fileA, fileB))
			if err == nil {
				t.Fatal("expected error for invalid regex, got nil")
			}
			if got := err.Error(); got != tt.want {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCLITrimPatterns(t *testing.T) {
	t.Parallel()

	// Create test files with prefixed data
	fileA := writeTempFile(t, []string{"prefix_alpha", "prefix_beta", "prefix_gamma"})
	fileB := writeTempFile(t, []string{"prefix_beta", "prefix_gamma", "prefix_delta"})

	args := []string{"--trim-prefix", "prefix_", "-p", fileA, fileB}
	output, _ := runCLIWithArgs(t, args)

	// Should show "alpha" (only in A after trimming prefix)
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 1 || lines[0] != "alpha" {
		t.Errorf("expected single line 'alpha', got: %q", output)
	}
}

// elementsFromCLI runs the CLI over a single input and returns the Elements its Lines yield.
func elementsFromCLI(t *testing.T, lines []string, flags ...string) []string {
	t.Helper()
	args := append([]string{"--union", "--pipe"}, flags...)
	output, err := runCLIWithArgs(t, append(args, writeTempFile(t, lines), writeTempFile(t, nil)))
	if err != nil && !errors.Is(err, DiffFoundError{}) {
		t.Fatalf("unexpected error: %v", err)
	}
	// One Element per line; an Element may contain spaces
	return strings.FieldsFunc(output, func(r rune) bool { return r == '\n' })
}

func TestCLICaseFoldingMatchesAnyCase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		flag   string
		values []string
		lines  []string
	}{
		{"--trim-prefix", []string{"SRV-", "srv-", "Srv-"}, []string{"SRV-Web01", "srv-Web01", "Srv-Web01"}},
		{"--trim-suffix", []string{"-PROD", "-prod", "-Prod"}, []string{"Web01-PROD", "Web01-prod", "Web01-Prod"}},
		{"--delimiter", []string{"XY", "xy", "Xy"}, []string{"Web01XYfoo", "Web01xyfoo", "Web01Xyfoo"}},
		{"--extract", []string{`HOST=(\w+)`, `host=(\w+)`, `Host=(\w+)`}, []string{"HOST=Web01", "host=Web01", "Host=Web01"}},
	}

	for _, tt := range tests {
		for _, value := range tt.values {
			for _, line := range tt.lines {
				t.Run(tt.flag+" "+value+" on "+line, func(t *testing.T) {
					t.Parallel()
					assertStringSlice(t, elementsFromCLI(t, []string{line}, tt.flag, value), []string{"web01"})
				})
			}
		}
	}
}

func TestCLICaseFoldingCoversNonASCIILetters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		flag  string
		value string
		lines []string
		want  []string
	}{
		{"prefix with final sigma", "--trim-prefix", "οδος-", []string{"ΟΔΟΣ-Web01"}, []string{"web01"}},
		{"suffix with final sigma", "--trim-suffix", "-οδος", []string{"Web01-ΟΔΟΣ"}, []string{"web01"}},
		{"delimiter with final sigma", "--delimiter", "ς", []string{"Web01Σfoo"}, []string{"web01"}},
		{"extract with final sigma", "--extract", `οδος=(\w+)`, []string{"ΟΔΟΣ=Web01"}, []string{"web01"}},
		{"extract from dotted capital I", "--extract", `i\w+`, []string{"İstanbul01"}, []string{"istanbul01"}},
		{"dotless i stays a letter of its own", "--trim-prefix", "I", []string{"ısı", "Isı"}, []string{"sı", "ısı"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertStringSlice(t, elementsFromCLI(t, tt.lines, tt.flag, tt.value), tt.want)
		})
	}
}

func TestCLICaseSensitiveMatchesExactCase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		flag  string
		value string
		lines []string
		want  []string
	}{
		{"--trim-prefix", "SRV-", []string{"SRV-Web01", "srv-Web02"}, []string{"Web01", "srv-Web02"}},
		{"--trim-suffix", "-PROD", []string{"Web01-PROD", "Web02-prod"}, []string{"Web01", "Web02-prod"}},
		{"--delimiter", "X", []string{"Web01Xfoo", "Web02xfoo"}, []string{"Web01", "Web02xfoo"}},
		{"--extract", `HOST=(\w+)`, []string{"HOST=Web01", "host=Web02"}, []string{"Web01"}},
	}

	for _, tt := range tests {
		t.Run(tt.flag, func(t *testing.T) {
			t.Parallel()
			assertStringSlice(t, elementsFromCLI(t, tt.lines, "--case-sensitive", tt.flag, tt.value), tt.want)
		})
	}
}

func TestCLIFormatJSON(t *testing.T) {
	t.Parallel()

	fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
	fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})

	args := []string{"--format", "json", "-i", fileA, fileB}
	output, _ := runCLIWithArgs(t, args)

	// Verify it's valid JSON and contains expected fields
	if !strings.Contains(output, `"operation": "intersection"`) {
		t.Errorf("expected JSON with operation field, got: %q", output)
	}
	if !strings.Contains(output, `"beta"`) {
		t.Errorf("expected JSON with 'beta' in results, got: %q", output)
	}
	if !strings.Contains(output, `"gamma"`) {
		t.Errorf("expected JSON with 'gamma' in results, got: %q", output)
	}
}

func TestCLIFormatCSV(t *testing.T) {
	t.Parallel()

	fileA := writeTempFile(t, []string{"alpha", "beta", "gamma"})
	fileB := writeTempFile(t, []string{"beta", "gamma", "delta"})

	args := []string{"--format", "csv", fileA, fileB}
	output, _ := runCLIWithArgs(t, args)

	// Verify CSV format with header and data
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected at least 2 lines (header + data), got %d", len(lines))
	}
	if lines[0] != "set,value" {
		t.Errorf("expected CSV header 'set,value', got: %q", lines[0])
	}
	// Should have A-B entry for "alpha"
	if !strings.Contains(output, "A-B,alpha") {
		t.Errorf("expected 'A-B,alpha' in CSV output, got: %q", output)
	}
	// Should have B-A entry for "delta"
	if !strings.Contains(output, "B-A,delta") {
		t.Errorf("expected 'B-A,delta' in CSV output, got: %q", output)
	}
}

func TestCLIExtractKeepsRegexMeaning(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		pattern string
		lines   []string
		want    []string
	}{
		{"negated class escape", `\D+`, []string{"HOST=Web01"}, []string{"host=web"}},
		{"every alternative", `HOST=\w+|NAME=\w+`, []string{"host=Web01", "name=Web02"}, []string{"host=web01", "name=web02"}},
		{"uppercase class", `[A-Z]+`, []string{"web01"}, []string{"web"}},
		{"lowercase class", `[a-z]+`, []string{"WEB01"}, []string{"web"}},
		{"inline flag matches the folded line", `(?-i)host=(\w+)`, []string{"HOST=Web01"}, []string{"web01"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertStringSlice(t, elementsFromCLI(t, tt.lines, "--extract", tt.pattern), tt.want)
		})
	}
}

func TestCLIExtractUsesFirstGroupThatTookPart(t *testing.T) {
	t.Parallel()

	// With -c the Elements are want as written; without it they are lowercased.
	tests := []struct {
		name    string
		pattern string
		lines   []string
		want    []string
	}{
		{"group in each alternative", `HOST=(\w+)|NAME=(\w+)`, []string{"HOST=Web01", "NAME=Web02"}, []string{"Web01", "Web02"}},
		{"skipped optional first group", `(HOST=)?NAME=(\w+)`, []string{"NAME=Web02"}, []string{"Web02"}},
		{"several groups took part", `(\w+)=(\w+)`, []string{"Host=Web01"}, []string{"Host"}},
		{"alternative without a group", `HOST=(\w+)|Localhost`, []string{"HOST=Web01", "Localhost"}, []string{"Localhost", "Web01"}},
		{"only group skipped", `HOST=(\w+)?`, []string{"HOST="}, []string{"HOST="}},
		{"only group captured empty text", `HOST=(\w*)`, []string{"HOST="}, nil},
		{"first group captured empty text", `HOST=(\w*);(\w+)`, []string{"HOST=;Web01"}, nil},
		{"no match", `HOST=(\w+)|NAME=(\w+)`, []string{"PORT=22"}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertStringSlice(t, elementsFromCLI(t, tt.lines, "--case-sensitive", "--extract", tt.pattern), tt.want)

			var folded []string
			for _, element := range tt.want {
				folded = append(folded, strings.ToLower(element))
			}
			assertStringSlice(t, elementsFromCLI(t, tt.lines, "--extract", tt.pattern), folded)
		})
	}
}

func TestCLIExtractReportsDifferenceFromLaterAlternative(t *testing.T) {
	t.Parallel()

	fileA := writeTempFile(t, []string{"HOST=web01", "NAME=web02"})
	fileB := writeTempFile(t, nil)

	output, err := runCLIWithArgs(t, []string{"--pipe", "--extract", `HOST=(\w+)|NAME=(\w+)`, fileA, fileB})
	assertDiffFound(t, err)
	if want := "web01\nweb02\n"; output != want {
		t.Errorf("got output %q, want %q", output, want)
	}
}

func TestCLIIgnoreFQDNReportsDifferingIPAddresses(t *testing.T) {
	t.Parallel()

	fileA := writeTempFile(t, []string{"10.0.0.1", "10.0.0.2", "web01.example.com"})
	fileB := writeTempFile(t, []string{"10.9.9.9", "web01"})

	output, err := runCLIWithArgs(t, []string{"--ignore-fqdn", fileA, fileB})
	assertDiffFound(t, err)

	want := "Difference of " + fileA + " - " + fileB + ":\n10.0.0.1\n10.0.0.2\n" +
		"\nDifference of " + fileB + " - " + fileA + ":\n10.9.9.9\n"
	if output != want {
		t.Errorf("got output %q, want %q", output, want)
	}
}

func TestCLIIgnoreFQDNKeepsIPAddressesWhole(t *testing.T) {
	t.Parallel()

	addresses := []string{
		"10.0.0.1",
		"::ffff:10.0.0.1",
		"2001:db8::1",
		"fe80::1%eth0.100",
		"10.0.0.1:22",
		"[::ffff:10.0.0.1]:22",
		"[2001:db8::1]:22",
		"10.0.0.0/24",
		"::ffff:10.0.0.0/120",
		"2001:db8::/32",
	}

	for _, address := range addresses {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			assertStringSlice(t, elementsFromCLI(t, []string{address}, "--ignore-fqdn"), []string{address})
		})
	}
}

func TestCLIIgnoreFQDNSeparatesAddressesBySuffix(t *testing.T) {
	t.Parallel()

	got := elementsFromCLI(t, []string{"10.0.0.1", "10.0.0.1:22", "10.0.0.1/32"}, "--ignore-fqdn")
	assertStringSlice(t, got, []string{"10.0.0.1", "10.0.0.1/32", "10.0.0.1:22"})
}

func TestCLIIgnoreFQDNKeepsAddressInFirstColumn(t *testing.T) {
	t.Parallel()

	assertStringSlice(t, elementsFromCLI(t, []string{"10.0.0.1,rack4"}, "--ignore-fqdn"), []string{"10.0.0.1"})
}

func TestCLIIgnoreFQDNStripsEverythingElse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		line string
		want string
	}{
		{"web01.example.com", "web01"},
		{"web01.example.com:22", "web01"},
		{"10.0.0.1.example.com", "10"},
		{"10.0.0", "10"},
		{"999.0.0.1", "999"},
		{"fe80::1%eth0 web.example.com", "fe80::1%eth0 web"},
	}

	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			t.Parallel()
			assertStringSlice(t, elementsFromCLI(t, []string{tt.line}, "--ignore-fqdn"), []string{tt.want})
		})
	}
}

func TestCLIHelpSaysIgnoreFQDNKeepsIPAddresses(t *testing.T) {
	t.Parallel()

	usage := newRootCmd().Flags().Lookup("ignore-fqdn").Usage
	if !strings.Contains(usage, "IP addresses") {
		t.Errorf("--ignore-fqdn help %q does not mention IP addresses", usage)
	}
}
