package driver_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestZxutilsStreamingEdges pins the byte-exact behavior of the streaming
// line tools on inputs where GNU's behavior is easy to get wrong: a missing
// final newline, CRLF line endings, and duplicates. The expected bytes are GNU's
// output. Each case runs three ways (file argument, stdin redirected from a
// file, and stdin from a pipe) because `tail` has a seek path and a ring path.
func TestZxutilsStreamingEdges(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	entry, root, err := driver.ResolveEntry("../../examples/zxutils")
	if err != nil {
		t.Fatalf("ResolveEntry: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "zxutils")
	em := diag.NewEmitter()
	if _, ok := driver.Build(entry, bin, driver.Options{Root: root}, em); !ok {
		em.Render(os.Stderr, em.FirstFileID())
		t.Fatal("zxutils build failed")
	}

	dir := t.TempDir()
	inputs := map[string]string{
		"nonl.txt": "b\na\n\nc",
		"crlf.txt": "x\r\ny\r\n",
		"dups.txt": "a\na\nb\nb\nb\nc",
	}
	for name, body := range inputs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		args []string // tool arguments; the input file is appended
		file string
		want string
	}{
		{[]string{"grep", "a"}, "nonl.txt", "a\n"},
		{[]string{"uniq"}, "dups.txt", "a\nb\nc\n"},
		{[]string{"sort"}, "nonl.txt", "\na\nb\nc\n"},
		{[]string{"head", "-n", "2"}, "nonl.txt", "b\na\n"},
		{[]string{"tail", "-n", "2"}, "nonl.txt", "\nc"},
		{[]string{"tail", "-n", "1"}, "crlf.txt", "y\r\n"},
		{[]string{"tail", "-n", "2"}, "dups.txt", "b\nc"},
		{[]string{"uniq"}, "crlf.txt", "x\r\ny\r\n"},
		{[]string{"sort"}, "crlf.txt", "x\r\ny\r\n"},
		{[]string{"head", "-n", "3"}, "crlf.txt", "x\r\ny\r\n"},
	}

	for _, c := range cases {
		path := filepath.Join(dir, c.file)
		// Tool name is args[0]; GNU-style arguments follow; the input is last.
		tool := c.args[0]
		rest := c.args[1:]

		// 1. File argument.
		var out bytes.Buffer
		cmd := exec.Command(bin, append(append([]string{tool}, rest...), path)...)
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v %s (file): %v", c.args, c.file, err)
		}
		if out.String() != c.want {
			t.Errorf("%v %s (file): got %q, want %q", c.args, c.file, out.String(), c.want)
		}

		// 2. Stdin redirected from a regular file: the seekable path for tail.
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		cmd = exec.Command(bin, append([]string{tool}, rest...)...)
		cmd.Stdin = f
		cmd.Stdout = &out
		err = cmd.Run()
		f.Close()
		if err != nil {
			t.Fatalf("%v %s (redirect): %v", c.args, c.file, err)
		}
		if out.String() != c.want {
			t.Errorf("%v %s (redirect): got %q, want %q", c.args, c.file, out.String(), c.want)
		}

		// 3. Stdin from a pipe: tail's ring path.
		out.Reset()
		cmd = exec.Command(bin, append([]string{tool}, rest...)...)
		cmd.Stdin = bytes.NewReader([]byte(inputs[c.file]))
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v %s (pipe): %v", c.args, c.file, err)
		}
		if out.String() != c.want {
			t.Errorf("%v %s (pipe): got %q, want %q", c.args, c.file, out.String(), c.want)
		}
	}
}
