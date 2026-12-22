// Package plan holds mergecheck's pure decision logic: which branch pairs to
// test, how to find the repo's test command, and how to read failing test names
// out of arbitrary test output. Nothing here touches the filesystem beyond
// reading config files, which keeps it cheap to unit-test.
package plan

import (
	"os"
	"path/filepath"
	"strings"
)

// Pairs returns every unordered pair of indices in [0,n), in a stable order:
// (0,1), (0,2), … (1,2), … This is the search space for attributing a combined
// failure to the two branches responsible.
func Pairs(n int) [][2]int {
	var out [][2]int
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			out = append(out, [2]int{i, j})
		}
	}
	return out
}

// TestCommand is a resolved test command plus the file that decided it.
type TestCommand struct {
	Command string
	Source  string // ".mergecheck.toml", "package.json", "go.mod", "Makefile", "Cargo.toml"
}

// DetectTestCommand finds the command to run in dir. A .mergecheck.toml `test`
// key wins; otherwise DetectTestFile decides.
func DetectTestCommand(dir string) (TestCommand, bool) {
	if b, err := os.ReadFile(filepath.Join(dir, ConfigFile)); err == nil {
		if cmd, ok := ParseTomlTest(string(b)); ok {
			return TestCommand{Command: cmd, Source: ConfigFile}, true
		}
	}
	return DetectTestFile(dir)
}

// DetectTestFile picks a command from the first of package.json / go.mod /
// Makefile / Cargo.toml present in dir.
func DetectTestFile(dir string) (TestCommand, bool) {
	for _, c := range []struct{ file, cmd string }{
		{"package.json", "npm test"},
		{"go.mod", "go test ./..."},
		{"Makefile", "make test"},
		{"Cargo.toml", "cargo test"},
	} {
		if fileExists(filepath.Join(dir, c.file)) {
			return TestCommand{Command: c.cmd, Source: c.file}, true
		}
	}
	return TestCommand{}, false
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// ParseTomlTest extracts the `test = "..."` string from a .mergecheck.toml. It
// is deliberately a tiny parser: mergecheck reads exactly one key and must not
// pull in a TOML dependency. It scans every line, so the key may sit at the top
// level or inside a table, and it reads only the quoted value, so trailing
// comments and '#' inside the value are handled correctly.
func ParseTomlTest(content string) (string, bool) {
	return parseString(content, "test")
}

func parseString(content, key string) (string, bool) {
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		quote := v[0]
		if quote != '"' && quote != '\'' {
			continue // not a string value
		}
		end := closingQuote(v)
		if end < 0 {
			continue // unterminated string
		}
		return v[1:end], true
	}
	return "", false
}
