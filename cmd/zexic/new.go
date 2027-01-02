package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// scaffoldFiles is the starting layout `zexic new` writes. It is the smallest
// project the loader accepts: an entry file, one module reached by `use`, an
// empty lib/ for installed packages, and a .gitignore for build output.
var scaffoldFiles = map[string]string{
	"main.zx": `use greet;

fn main() -> i32 {
    println(greet::hello("world"));
    0
}
`,
	"greet.zx": `// greet is a module: everything is private unless marked pub.
pub fn hello(name: str) -> String {
    return f"hello, {name}!";
}
`,
	"README.md": `# %[1]s

A Zexi project. Run it with:

    zexic run .

Add code by creating a .zx file next to main.zx and importing it with
` + "`use name;`" + `. Install a C-backed package with ` + "`zexic add <name>`" + `
(it lands in lib/). See docs/26-writing-zexi.md in the Zexi repository.
`,
	".gitignore":   "*.bin\n/build/\n",
	"lib/.gitkeep": "",
}

// cmdNew creates a new project directory. It refuses to write into a
// directory that already has content, so it never overwrites work.
func cmdNew(c cli) int {
	if len(c.positional) == 0 {
		fmt.Fprintln(os.Stderr, "zexic new: expected a directory name, like `zexic new myapp`")
		return 2
	}
	dir := c.positional[0]
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		fmt.Fprintf(os.Stderr, "zexic new: %s already exists and is not empty\n", dir)
		return 1
	}
	name := filepath.Base(filepath.Clean(dir))
	for rel, body := range scaffoldFiles {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "zexic new: %v\n", err)
			return 1
		}
		body = strings.ReplaceAll(body, "%[1]s", name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "zexic new: %v\n", err)
			return 1
		}
	}
	fmt.Printf("created %s\n  cd %s && zexic run .\n", dir, dir)
	return 0
}
