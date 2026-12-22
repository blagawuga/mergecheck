package plan

import (
	"reflect"
	"testing"
)

// The inputs are trimmed from real runs of each tool.
func TestExtractFailuresRunners(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want []string
	}{
		"jest":       {"    ✕ adds numbers (3 ms)\n    ✓ ok\n\n  ● math › adds numbers\n\n  ● Console\n", []string{"math › adds numbers"}},
		"vitest":     {"   ❯ math (2)\n     × adds numbers 8ms\n\n FAIL  v/a.test.mjs > math > adds numbers\n", []string{"v/a.test.mjs > math > adds numbers"}},
		"mocha":      {"    1) adds numbers\n\n  1 passing (4ms)\n  1 failing\n\n  1) math\n       adds numbers:\n\n      AssertionError: 2 == 3\n", []string{"math adds numbers"}},
		"cargo":      {"test tests::adds ... FAILED\n\nfailures:\n    tests::adds\n", []string{"tests::adds"}},
		"node tap":   {"    not ok 1 - adds numbers\n    ok 2 - ok\n", []string{"adds numbers"}},
		"node spec":  {"✖ adds numbers (1.5ms)\n✖ failing tests:\n", []string{"adds numbers"}},
		"colour":     {"\x1b[31mFAILED\x1b[0m tests/test_a.py::test_add - assert\r\n", []string{"tests/test_a.py::test_add"}},
		"step list":  {"  1) Install dependencies\n  2) Build\n", nil},
		"no failure": {"ok\n", nil},
	} {
		if got := ExtractFailures(c.out); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig("test = \"npm test\" # c\nsetup = 'npm ci'\ncopy = [\n  \".env\", # secrets\n  'a#b',\n]\n")
	want := Config{Test: "npm test", Setup: "npm ci", Copy: []string{".env", "a#b"}}
	if err != nil || !reflect.DeepEqual(c, want) {
		t.Fatalf("got %+v, %v", c, err)
	}
	for _, bad := range []string{`copy = ".env"`, `copy = [".env"`, `copy = [env]`} {
		if _, err := ParseConfig(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}

func TestTail(t *testing.T) {
	if got := Tail("a\nb\nc\n\n", 2, 100); got != "b\nc" {
		t.Errorf("lines: %q", got)
	}
	if got := Tail("héllo", 5, 4); got != "llo" {
		t.Errorf("bytes: %q", got)
	}
}
