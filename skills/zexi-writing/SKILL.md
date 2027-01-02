---
name: zexi-writing
description: Write, check, run, and split Zexi (.zx) programs with the least typing. Use when creating or editing Zexi code, starting a project, or answering "how do I write X in Zexi".
---

# Writing Zexi

## Start

```sh
zexic new myapp      # main.zx, greet.zx (a module), lib/, README.md
cd myapp && zexic run .
zexic check .        # types and borrows only, no binary
```

A directory is a project: `zexic` looks for `main.zx`, then `src/main.zx`.

## Less typing (all of these compile today)

- Semicolons are optional. A newline ends a statement.
- Interpolate with `f"...{name} has {n + 1} bytes"`. Any expression works in a hole.
- Default and named arguments: `fn area(w: i64, h: i64 = 10) -> i64`, called as `area(5, h = 3)`.
- The return type can be omitted: it is the type of the last expression (`fn square(n: i64) { n * n }` returns `i64`). Write `-> T` when you use `return` with a value, or when the function calls itself.
- `println` takes any printable arguments and separates them with spaces.
- `?` returns early on `Err`: `let n = parse(s)?;`.
- Dotted imports: `import http.server;`, then `server::Router`. Use `use name;` for a file or std module.

## Ownership without ceremony

- Prefer borrowing over copying: take `&T` to read, `&mut T` to change.
- Owning values (`String`, `Vec`, `HashMap`, structs holding them) move on assignment. Pass `&x` to keep using `x`.
- `mut` is optional: a `let` is mutable when its block changes it. Write `let mut` to state that up front, or leave it off. Add `.clone()` only when you need two owners.
- A `println` or f-string borrows its arguments; it never moves them.

## Gotchas (checked against the compiler)

- `vec![a, b, c]` builds a Vec from its elements. Its element type comes from the binding or parameter it lands in, so write `let v: Vec<i64> = vec![1, 2, 3];`. Without that context it is an error (E0282). For an empty or incremental Vec, use `Vec::new()` or `Vec::with_capacity(n)` and `push`.
- Write string views as `str` (or `&str`, the same type). A literal fills it, and a shared `&String` converts to it in a `let`, a field, an argument, a return, or a `Vec` push. `&mut String` does not convert.
- `Err` takes a `String`: write `Err(String::from("empty"))`, not `Err("empty")`.
- A worked example that compiles and runs:

```zx
use greet;

fn area(w: i64, h: i64 = 10) -> i64 { w * h }

fn parse(s: str) -> Result<i64, String> {
    if s.len() == 0 { return Err(String::from("empty")); }
    return Ok(7);
}

fn run() -> Result<i64, String> {
    let n = parse("x")?
    println(f"n={n} area={area(5, h = 3)} {greet::hello("a")}")
    Ok(n)
}

fn main() -> i32 {
    match run() {
        Ok(v) => { println(v); 0 }
        Err(e) => { println(e); 1 }
    }
}
```

## Split code

- One concern per file. `use greet;` loads `greet.zx` next to the importer.
- `pub` makes an item visible to importers. Everything else stays private.
- Installed C-backed packages go in `lib/` (`zexic add <name>`).

## Check your work

1. `zexic check .` after every edit. Fix the first error, not all of them.
2. `zexic run .` for behaviour.
3. For a long-running program, keep the entry small and put logic in modules.

## Where the details are

- `docs/26-writing-zexi.md`: guided path from one file to a project.
- `docs/07-cheatsheet.md` section 7.15: the easy-way features.
- `docs/28-idiomatic-zexi.md`: style rules.
- `docs/20-projects-and-modules.md`: project layout and visibility.
