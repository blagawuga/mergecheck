package plan

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPairs(t *testing.T) {
	cases := []struct {
		n    int
		want [][2]int
	}{
		{0, nil},
		{1, nil},
		{2, [][2]int{{0, 1}}},
		{3, [][2]int{{0, 1}, {0, 2}, {1, 2}}},
		{4, [][2]int{{0, 1}, {0, 2}, {0, 3}, {1, 2}, {1, 3}, {2, 3}}},
	}
	for _, c := range cases {
		got := Pairs(c.n)
		if len(got) != len(c.want) {
			t.Fatalf("Pairs(%d) = %v, want %v", c.n, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("Pairs(%d)[%d] = %v, want %v", c.n, i, got[i], c.want[i])
			}
		}
	}
}

func TestParseTomlTest(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
		ok      bool
	}{
		{"plain", `test = "pnpm test"`, "pnpm test", true},
		{"single quotes", `test = 'go test ./...'`, "go test ./...", true},
		{"trailing comment", `test = "make test" # the suite`, "make test", true},
		{"hash inside value", `test = "echo a#b"`, "echo a#b", true},
		{"leading comment line", "# a note\ntest = \"cargo test\"", "cargo test", true},
		{"other keys", "timeout = \"5m\"\ntest = \"npm test\"", "npm test", true},
		{"inside a table", "[mergecheck]\ntest = \"make test\"", "make test", true},
		{"missing", `other = "x"`, "", false},
		{"empty", "", "", false},
		{"not a string", `test = 42`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ParseTomlTest(c.content)
			if ok != c.ok || got != c.want {
				t.Errorf("ParseTomlTest(%q) = (%q, %v), want (%q, %v)", c.content, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestDetectTestCommand(t *testing.T) {
	write := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	cases := []struct {
		name   string
		files  map[string]string
		want   string
		source string
		ok     bool
	}{
		{"toml wins", map[string]string{".mergecheck.toml": `test = "pnpm test"`, "package.json": "{}", "Makefile": "test:\n"}, "pnpm test", ".mergecheck.toml", true},
		{"package.json", map[string]string{"package.json": "{}"}, "npm test", "package.json", true},
		{"go.mod", map[string]string{"go.mod": "module x\n"}, "go test ./...", "go.mod", true},
		{"Makefile", map[string]string{"Makefile": "test:\n"}, "make test", "Makefile", true},
		{"Cargo.toml", map[string]string{"Cargo.toml": "[package]\n"}, "cargo test", "Cargo.toml", true},
		{"package.json beats go.mod", map[string]string{"package.json": "{}", "go.mod": "module x\n"}, "npm test", "package.json", true},
		{"go.mod beats Makefile", map[string]string{"go.mod": "module x\n", "Makefile": "test:\n"}, "go test ./...", "go.mod", true},
		{"nothing", map[string]string{"README.md": "hi"}, "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := DetectTestCommand(write(t, c.files))
			if ok != c.ok || got.Command != c.want || got.Source != c.source {
				t.Errorf("DetectTestCommand = (%+v, %v), want (%q from %q, %v)", got, ok, c.want, c.source, c.ok)
			}
		})
	}
}

func TestExtractFailures(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   []string
	}{
		{"go test", "ok  \tpkg\t0.1s\n--- FAIL: TestFoo (0.00s)\n--- FAIL: TestBar (0.00s)\nFAIL\n", []string{"TestFoo", "TestBar"}},
		{"generic", "FAIL: TestBuild\n", []string{"TestBuild"}},
		{"pytest", "FAILED tests/test_x.py::test_a\n", []string{"tests/test_x.py::test_a"}},
		{"tap", "not ok 1 - adds numbers\n", []string{"adds numbers"}},
		{"jest", "  ✕ renders the widget\n", []string{"renders the widget"}},
		{"dedupe", "--- FAIL: TestX (0.00s)\nFAIL: TestX\n", []string{"TestX"}},
		{"none", "all good\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ExtractFailures(c.output)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("ExtractFailures(%q) = %v, want %v", c.output, got, c.want)
			}
		})
	}
}
