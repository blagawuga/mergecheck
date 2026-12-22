package plan

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// Clean strips colour codes, carriage returns and invalid bytes from test output.
func Clean(output string) string {
	output = ansi.ReplaceAllString(output, "")
	output = strings.ReplaceAll(output, "\r\n", "\n")
	return strings.ToValidUTF8(output, "?")
}

// Tail returns the last maxLines lines of the cleaned output, capped at maxBytes.
func Tail(output string, maxLines, maxBytes int) string {
	s := strings.TrimRight(Clean(output), "\n \t")
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	s = strings.Join(lines, "\n")
	if len(s) > maxBytes {
		s = s[len(s)-maxBytes:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
	}
	return s
}

// failurePatterns are the runner formats that can each be read line by line.
var failurePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^--- FAIL:\s+(\S+)`),                // go test
	regexp.MustCompile(`(?m)^FAIL:\s+(\S+)`),                    // generic
	regexp.MustCompile(`(?m)^FAILED\s+(\S+)`),                   // pytest
	regexp.MustCompile(`(?m)^test (.+?) \.\.\. FAILED$`),        // cargo
	regexp.MustCompile(`(?m)^\s*not ok \d+\s+-\s+(.+)$`),        // TAP, node --test
	regexp.MustCompile(`(?m)^\s*✖\s+(.+?)\s+\([\d.]+m?s\)\s*$`), // node --test spec
}

// Jest and Vitest print each failure twice. The first pattern of a pair carries
// the full name; the second is used only when the first matches nothing.
var preferredPatterns = [][2]*regexp.Regexp{
	{ // jest
		regexp.MustCompile(`(?m)^\s*●\s+(.+)$`),
		regexp.MustCompile(`(?m)^\s*✕\s+(.+?)(?:\s+\(\d+\s*m?s\))?\s*$`),
	},
	{ // vitest
		regexp.MustCompile(`(?m)^\s*FAIL\s+(\S+ > .+)$`),
		regexp.MustCompile(`(?m)^\s*×\s+(.+?)(?:\s+\d+m?s)?\s*$`),
	},
}

var (
	mochaSummary = regexp.MustCompile(`^\s*\d+ failing\s*$`)
	mochaEntry   = regexp.MustCompile(`^\s*\d+\)\s+(.+)$`)
)

// mochaFailures reads the numbered list after "N failing". Numbered lines
// anywhere else are ordinary log output and are ignored.
func mochaFailures(output string) []string {
	var out []string
	lines := strings.Split(output, "\n")
	inSummary := false
	for i := 0; i < len(lines); i++ {
		if mochaSummary.MatchString(lines[i]) {
			inSummary = true
			continue
		}
		m := mochaEntry.FindStringSubmatch(lines[i])
		if !inSummary || m == nil {
			continue
		}
		name := strings.TrimSpace(m[1])
		// A title ends with ":"; nested suites put it on the following lines.
		for j := i + 1; !strings.HasSuffix(name, ":") && j < len(lines) && strings.TrimSpace(lines[j]) != ""; j++ {
			name += " " + strings.TrimSpace(lines[j])
		}
		out = append(out, strings.TrimSuffix(name, ":"))
	}
	return out
}

// ExtractFailures pulls failing test names out of raw test output. It returns a
// de-duplicated list. An empty result means the output did not match any known
// runner format; the caller still shows the raw tail.
func ExtractFailures(output string) []string {
	output = Clean(output)
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || name == "Console" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	matches := func(re *regexp.Regexp) (n int) {
		for _, m := range re.FindAllStringSubmatch(output, -1) {
			add(m[1])
			n++
		}
		return n
	}
	for _, re := range failurePatterns {
		matches(re)
	}
	for _, p := range preferredPatterns {
		if matches(p[0]) == 0 {
			matches(p[1])
		}
	}
	for _, name := range mochaFailures(output) {
		add(name)
	}
	return out
}
