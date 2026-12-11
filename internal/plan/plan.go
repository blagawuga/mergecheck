// Package plan holds mergecheck's pure decision logic: which branch pairs to
// test, how to find the repo's test command, and how to read failing test names
// out of arbitrary test output. Nothing here touches the filesystem beyond
// reading config files, which keeps it cheap to unit-test.
package plan

import (
	"os"
	"path/filepath"
	"regexp"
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
// key wins; otherwise the first of package.json / go.mod / Makefile / Cargo.toml
// present decides, in that order.
func DetectTestCommand(dir string) (TestCommand, bool) {
	if b, err := os.ReadFile(filepath.Join(dir, ".mergecheck.toml")); err == nil {
		if cmd, ok := ParseTomlTest(string(b)); ok {
			return TestCommand{Command: cmd, Source: ".mergecheck.toml"}, true
		}
	}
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
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "test" {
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
		end := -1
		for i := 1; i < len(v); i++ {
			if v[i] == '\\' && quote == '"' {
				i++ // skip the escaped character
				continue
			}
			if v[i] == quote {
				end = i
				break
			}
		}
		if end < 0 {
			continue // unterminated string
		}
		return v[1:end], true
	}
	return "", false
}

// failurePatterns recognise the failing-test lines emitted by the runners
// mergecheck is likely to meet. Order matters only for readability; results are
// de-duplicated.
var failurePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^--- FAIL:\s+(\S+)`),      // go test
	regexp.MustCompile(`(?m)^FAIL:\s+(\S+)`),          // generic / mergecheck fixtures
	regexp.MustCompile(`(?m)^FAILED\s+(\S+)`),         // pytest
	regexp.MustCompile(`(?m)^not ok \d+\s+-\s+(.+)$`), // TAP
	regexp.MustCompile(`(?m)^\s*✕\s+(.+)$`),           // jest / vitest
	regexp.MustCompile(`(?m)^\s*\d+\)\s+(\S+)`),       // jest summary
}

// ExtractFailures pulls failing test names out of raw test output. It returns a
// de-duplicated list in first-seen order. An empty result means the output did
// not match any known runner format; the caller still shows the raw tail.
func ExtractFailures(output string) []string {
	seen := map[string]bool{}
	var out []string
	for _, re := range failurePatterns {
		for _, m := range re.FindAllStringSubmatch(output, -1) {
			name := strings.TrimSpace(m[1])
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}
