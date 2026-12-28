package plan

import (
	"errors"
	"fmt"
	"strings"
)

// ConfigFile is the per-repo configuration file name.
const ConfigFile = ".mergecheck.toml"

// Config is what mergecheck reads from .mergecheck.toml.
type Config struct {
	Test  string   // the test command
	Setup string   // run in the scratch tree before the tests, e.g. "npm ci"
	Copy  []string // untracked paths carried over from the checkout, e.g. ".env"
}

// ParseConfig reads the three keys mergecheck understands. It is deliberately a
// tiny parser rather than a TOML dependency: quoted strings, and an array of
// quoted strings (which may span lines) for copy.
func ParseConfig(content string) (Config, error) {
	var c Config
	for _, raw := range strings.Split(content, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(raw), "=")
		k = strings.TrimSpace(k)
		if v = strings.TrimSpace(v); ok && (k == "test" || k == "setup") &&
			(v == "" || (v[0] != '"' && v[0] != '\'') || closingQuote(v) < 0) {
			return c, fmt.Errorf("%s must be a quoted string, e.g. %s = \"npm test\"", k, k)
		}
	}
	c.Test, _ = parseString(content, "test")
	c.Setup, _ = parseString(content, "setup")

	lines := strings.Split(content, "\n")
	for i, raw := range lines {
		k, v, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok || strings.TrimSpace(k) != "copy" {
			continue
		}
		list, err := parseArray(strings.Join(append([]string{v}, lines[i+1:]...), "\n"))
		if err != nil {
			return c, err
		}
		c.Copy = list
	}
	return c, nil
}

// parseString extracts the `key = "..."` string from a .mergecheck.toml. It
// scans every line, so the key may sit at the top level or inside a table, and
// it reads only the quoted value, so trailing comments and '#' inside the value
// are handled correctly.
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

var errCopy = errors.New(`copy must be an array of quoted strings, e.g. copy = [".env"]`)

// parseArray reads `[ "a", 'b', ]` from the start of s, skipping comments.
func parseArray(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") {
		return nil, errCopy
	}
	var out []string
	for i := 1; i < len(s); i++ {
		switch ch := s[i]; ch {
		case ' ', '\t', '\r', '\n', ',':
		case '#':
			for i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		case ']':
			return out, nil
		case '"', '\'':
			end := closingQuote(s[i:])
			if end < 0 {
				return nil, errCopy
			}
			out = append(out, s[i+1:i+end])
			i += end
		default:
			return nil, errCopy
		}
	}
	return nil, errCopy
}

// closingQuote returns the index of the quote that closes the string starting at
// v[0], or -1. Backslash escapes apply to double-quoted strings only.
func closingQuote(v string) int {
	for i := 1; i < len(v); i++ {
		if v[i] == '\\' && v[0] == '"' {
			i++
			continue
		}
		if v[i] == v[0] {
			return i
		}
	}
	return -1
}
