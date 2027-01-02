package main

import (
	"os"
	"testing"
)

// TestParseArgsRejectsUnknownFlags keeps a mistyped flag from silently building
// the program with different settings than the user asked for.
func TestParseArgsRejectsUnknownFlags(t *testing.T) {
	c := parseArgs([]string{"--opt-lelvel=2", "main.zx"})
	if len(c.unknown) != 1 || c.unknown[0] != "--opt-lelvel=2" {
		t.Fatalf("unknown = %v, want the mistyped flag", c.unknown)
	}
	if c.optLevel != "" {
		t.Fatalf("optLevel = %q, want it untouched", c.optLevel)
	}
	// Program arguments after `--` are not compiler flags.
	c = parseArgs([]string{"main.zx", "--", "--not-a-flag"})
	if len(c.unknown) != 0 {
		t.Fatalf("program arguments were treated as flags: %v", c.unknown)
	}
	if len(c.progArgs) != 1 || c.progArgs[0] != "--not-a-flag" {
		t.Fatalf("progArgs = %v", c.progArgs)
	}
}

// TestParseArgsOptimizationShorthand accepts the spellings people type.
func TestParseArgsOptimizationShorthand(t *testing.T) {
	for _, tc := range []struct{ arg, want string }{
		{"-O0", "0"}, {"-O2", "2"}, {"-Os", "s"}, {"-Oz", "z"},
		{"--opt-level=3", "3"},
	} {
		c := parseArgs([]string{tc.arg, "main.zx"})
		if c.optLevel != tc.want {
			t.Errorf("%s gave optLevel %q, want %q", tc.arg, c.optLevel, tc.want)
		}
		if len(c.unknown) != 0 {
			t.Errorf("%s was reported as unknown", tc.arg)
		}
	}
}

// TestParseArgsCacheAndBounds checks the flags that change diagnostics and
// `run`'s caching without changing the program.
func TestParseArgsCacheAndBounds(t *testing.T) {
	c := parseArgs([]string{"--report-bounds", "--no-cache", "main.zx"})
	if !c.reportBounds || !c.noCache {
		t.Fatalf("reportBounds=%v noCache=%v, want both true", c.reportBounds, c.noCache)
	}
	if len(c.unknown) != 0 {
		t.Fatalf("flags were reported as unknown: %v", c.unknown)
	}
}

// TestParseArgsAdd checks the module-manager flags.
func TestParseArgsAdd(t *testing.T) {
	c := parseArgs([]string{"sqlite", "--force", "--dir=vendor"})
	if len(c.positional) != 1 || c.positional[0] != "sqlite" {
		t.Fatalf("positional = %v", c.positional)
	}
	if !c.force || c.addDir != "vendor" {
		t.Fatalf("force=%v dir=%q", c.force, c.addDir)
	}
	if c := parseArgs([]string{"--list"}); !c.list {
		t.Fatal("--list was not recorded")
	}
}

// TestNewScaffoldsRunnableProject checks that `zexic new` writes the files the
// loader needs and refuses to write into a directory that already has content.
func TestNewScaffoldsRunnableProject(t *testing.T) {
	dir := t.TempDir() + "/app"
	if code := cmdNew(parseArgs([]string{dir})); code != 0 {
		t.Fatalf("cmdNew exit %d", code)
	}
	for _, rel := range []string{"main.zx", "greet.zx", "README.md", ".gitignore", "lib/.gitkeep"} {
		if _, err := os.Stat(dir + "/" + rel); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}
	if code := cmdNew(parseArgs([]string{dir})); code == 0 {
		t.Errorf("cmdNew over an existing project succeeded; it must refuse")
	}
}
