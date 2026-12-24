# 16. Standard library reference

Every module below is built into the compiler: `use <module>;` needs no project
setup, no package download, and no extra C file. A module whose work is done in
C (`sys`, `regex`, `json`, `net`, `http`, `thread`, `sync`, `async`) carries that C inside its own
`.zx` file as a `c """..."""` block, so importing the module is all it takes to
link it. Any library can do the same — see [`17-extending.md`](17-extending.md).

Signatures are written as they are declared in `internal/driver/std/<module>.zx`
— that file *is* the implementation, so it is also the place to look for the
exact behaviour of an edge case.

## 16.1 `web` — the short way to build a site

`web` is a thin convenience layer over `http`, `html`, and `json`. It is the
module to reach for unless you need something it does not wrap.

<!-- check-only -->
```zx
use web;
use html;
use json;

fn home(req: &Request) -> Response {
    let mut v = html::vars();
    v.set("title", "Home");
    return web::page("index", &v);        // templates/index.html
}

fn api(req: &Request) -> Response {
    let mut doc = json::object();
    doc.set_int("ok", 1);
    return web::json_of(&doc);
}

fn main() -> i32 {
    let mut app = web::new_app();
    app.get("/", home);
    app.get("/api", api);
    app.views("templates");               // where `page` reads templates
    app.pages("public");                  // /about -> public/about.html
    app.files("/static", "public/assets");
    app.workers(4);
    return app.serve(8000);
}
```

| function / method | description |
| --- | --- |
| `new_app() -> App` | empty app |
| `app.get/post/put/delete(path, handler)` | register a handler; `{name}` segments are captured |
| `app.get_result/post_result/put_result/delete_result(path, handler)` | register a `Result<Response, String>` handler; `Err` becomes a logged 500 |
| `app.route(method, path, handler)` | any method |
| `app.route_result(method, path, handler)` | any method, `Result`-returning handler |
| `app.fallback(handler)` | replace the 404 handler |
| `app.before(mw)` / `app.after(mw)` | middleware around routing |
| `app.pages(root)` | serve a folder as the site (`/` → `index.html`, `/x` → `x.html` or `x/index.html`) |
| `http::project_path(path)` | resolve a relative folder against the entry directory; every folder argument in `web`/`http` goes through it, so `pages("public")` means *the project's* `public/`, not the shell's |
| `app.files(prefix, root)` | serve a folder under a URL prefix (longest prefix wins) |
| `app.views(dir)` | template folder used by `page` |
| `app.workers(n)` | threads `serve` uses (0 = two per core) |
| `app.dispatch(&mut req) -> Response` | route a parsed request without a socket |
| `app.serve_addr(addr = ":8000")` | serve on an address string |
| `app.serve(port = 8000, host = "0.0.0.0")` / `app.serve_local(port = 8000)` | run |
| `app.serve_n(port, max_requests)` | serve a request budget, then return (tests, one-shot tools) |
| `page(name, &vars) -> Response` | fill `templates/<name>.html` |
| `page_status(status, name, &vars)` | same, explicit status |
| `page_text(name, &vars) -> String` | the rendered body as a `String`; wraps in `templates/_layout.html` when it exists, filling its `{{@@content@@}}` slot |
| `page_string(name, &vars) -> String` | alias for `page_text` (the `page(path, values)` spelling) |
| `template_text(name)` / `template_path(name)` | the raw text / resolved path of a template |
| `html_page(body)` / `html_status(status, body)` | HTML responses |
| `text(body)` | plain-text response |
| `json_of(&value)` / `json_status(status, &value)` | JSON responses |
| `json_pair(key, value)` | `{"key": value}` |
| `json_ok()` | `{"ok": true}` |
| `error(status, message)` | `{"error": message}` with the given status |
| `bad_request(message)` / `not_found()` | `error(400, …)` / `error(404, …)` |
| `redirect(to)` | 302 with `Location` |
| `send_file(path)` | one file from disk with its MIME type |
| `params(req) -> Vars` | captured `{name}` segments |
| `query(req) -> Vars` | decoded query string |
| `form(req) -> Vars` | `application/x-www-form-urlencoded` body |
| `value(req, name)` | one value: query first, then the body |
| `json_body(req) -> json::Value` | parse the body (`null` when it is not JSON) |
| `views(dir)` / `views_dir(dir)` | template folder for the default mux |
| `get/post/put/delete(path, handler)`, `files`, `pages`, `serve*` | the same API on the process-wide default mux |

`App::serve_n` and `App::serve` return non-zero only when the address cannot be
bound.

## 16.2 `html` — escaping, widgets, templates

| function | description |
| --- | --- |
| `escape(s)` / `escape_bytes(&[u8])` | `& < > " '` → entities, from text or bytes |
| `attr(s)` | escape for an attribute value |
| `url_query(s)` / `url_query_bytes(&[u8])` | percent-encode a query component |
| `page(title, body)` / `page_with(title, head, body)` | a complete HTML document |
| `tag(name, text)` | `<name>text</name>` with the text escaped |
| `heading(level, text)` | `<h1>`…`<h6>` (level clamped to 1–6) |
| `link(href, text)` | anchor with both parts escaped |
| `list(items)` / `ordered_list(items)` | `<ul>` / `<ol>` from `Vec<String>` |
| `table(headers, rows)` | escaped table from a header row and rows |
| `json_script(id, json)` | `<script type="application/json">` that cannot be closed early |
| `script_safe(text)` | escape `<` so text can sit inside a script |
| `template(tpl, &vars)` | fill `{{name}}` / `{{name\|raw}}` from a `Vars` |
| `template_map(tpl, &map)` | the same, from a `HashMap<String, String>` |
| `template_pairs(tpl, &pairs)` | the same, from flattened key/value pairs |

`Vars` is the builder `page` takes:

<!-- fragment -->
```zx
let mut v = html::vars();
v.set("title", "Home");          // str
v.set_int("count", 3);           // i64
v.set_bool("admin", true);
v.get("title")                   // String ("" when unset)
v.has("title")                   // bool
v.len()                          // usize
html::Vars::from_map(map)        // take an existing map
```

Template rules: `{{name}}` is escaped, `{{name|raw}}` is inserted verbatim,
`{{{{` writes a literal `{{`, and an unknown name inserts nothing.

## 16.3 `http` — server and client

**Client** (urllib-shaped):

| function | description |
| --- | --- |
| `fetch(url) -> Response` / `get(url)` | GET |
| `post(url, body)`, `post_json(url, json)`, `post_form_url(url, form)` | POST with the right content type |
| `put_url(url, body)`, `delete_url(url)` | other methods |
| `request(method, url, body = "", content_type = "")` | any method |
| `get_status(url) -> i32` | status code only |
| `download(url, dest) -> Response` | write the body to a file |
| `Client::new()`, `.set_header(k, v)`, `.get/post/...` | a reusable client with settings (`timeout_ms`, `follow_redirects`, `max_redirects`, `user_agent` are fields) |
| `get_raw(host, port, path)`, `post_raw(...)` | talk to a host:port directly |
| `parse_url(raw) -> Url`, `url_encode`, `url_decode`, `query_value` | URL helpers |
| `parse_response(raw) -> Response` | parse a raw HTTP response |

`Response` fields: `status`, `content_type`, `headers`, `body`; methods
`ok()`, `header(name)`, `content_length()`, `set_header(name, value)`,
`set_cookie(name, value)`.

**Server**:

| function | description |
| --- | --- |
| `new_app() -> Router` | router |
| `router.get/post/put/delete/add(method, …)`, `set_fallback`, `use_before`, `use_after` | registration |
| `router.get_result/post_result/put_result/delete_result/add_result(method, …)` | `Result<Response, String>` handlers |
| `router.files(prefix, root)`, `router.pages(root)`, `router.views(dir)` | folder mounts |
| `serve(router, port, host)` / `serve_local(router, port)` / `serve_n(router, max_requests, …)` | single-threaded serving |
| `serve_workers(router, workers = 0, port, host)` | pooled serving (0 = two threads per core) |
| `serve_workers_n(router, workers, max_requests, …)` | pooled with a budget |
| `listen(addr)`, `listen_n(addr, max_requests)`, `listen_workers(addr, workers)` | default-mux entry points |
| `handle_get/handle_post/handle_put/handle_delete(path, fn)` | default-mux routes |
| `handle_get_result/handle_post_result/handle_put_result/handle_delete_result(path, fn)` | default-mux routes returning `Result<Response, String>` |
| `serve_file(path)`, `serve_static(root, url_path)`, `serve_page(root, url_path)` | file responses |
| `serve_dir(root, port)`, `serve_dir_n`, `serve_dir_local` | serve a folder with no code |
| `project_path(path)` | resolve a relative folder against the entry directory |
| `parse_request(raw) -> Request`, `read_request(&conn)`, `send_response(&conn, &resp)`, `send_response_head(&conn, &resp)` | low level (`send_response_head` writes headers only, for HEAD) |
| `requests_served()`, `connections_served()`, `stop_serving()`, `serving_stopped()`, `reset_stats()` | pool control |

`Request` exposes `method`, `path`, `body`, `headers`, `query`, and methods
`param(name)`, `raw_query()`, `collect_params(&mut map)`, `collect_query`,
`collect_form`, `header(name)`, `wants_keep_alive()`.

## 16.4 `json`

| function | description |
| --- | --- |
| `object()` / `array()` | empty containers (`Value`) |
| `null()`, `of_bool`, `of_int`, `of_num`, `of_str`, `of_string` | constructors |
| `Value::set(key, value)`, `set_int`, `set_num`, `set_bool`, `set_str`, `push(value)`, `push_int`, `push_str` | builders |
| `Value::kind()` | 0 null, 1 bool, 2 int, 3 num, 4 str, 5 array, 6 object |
| `Value::as_int()` / `as_num()` / `as_str()` / `as_bool()` / `is_null()` | readers |
| `Value::get(key)`, `at(index)`, `len()`, `has(key)` | lookup |
| `stringify(&v)` / `pretty(&v, indent = 2)` | to text |
| `parse(raw) -> Result<Value, String>` | from text |
| `valid(raw) -> bool` | syntax check only |
| `quote(s)` | a JSON string literal |

Integers stay exact `i64`, doubles print in the shortest form that reads back,
and object key order is preserved.

## 16.5 `net`

| function | description |
| --- | --- |
| `connect(host, port, timeout_ms = 30000) -> Conn` | TCP client |
| `connect_local(port, timeout_ms)` | loopback TCP client |
| `listen_tcp(host, port) -> Server` / `listen_local(port)` | TCP listener |
| `resolve(host) -> String` | first IPv4 address, `""` when it does not resolve |
| `cpu_count() -> i32` | available cores |
| `poll_read(fd, ms)` | 1 readable, 0 timeout, −1 error |
| `udp_bind(host, port) -> Udp` / `udp_bind_local(port)` | UDP socket |
| `Udp::send_to(host, port, data)`, `recv_from() -> Datagram`, `close()` | datagrams |
| `last_error()`, `error_string(code)` | error text |

`Conn`: `read_some(buf)`, `write(bytes)`, `read_line()`, `read_head()`,
`peer()`, `local_port()`, `timeout(ms)`, `shutdown_write()`, `close()`, `fd()`.
`Server`: `accept()`, `accept_timeout(ms)`, `port()`, `fd()`, `set_nonblocking()`,
`close()`. `Datagram` carries `data`, `host`, `port`.

## 16.6 `thread`

| function | description |
| --- | --- |
| `spawn(f: fn(i64) -> i64, arg)` / `spawn2` / `spawn_void` | start a thread |
| `join(handle) -> i64` | wait and take the result |
| `Thread::new/spawn/join` | the handle form |
| `chan_new(cap)` → `Chan` | bounded channel |
| `Chan::send/recv/try_recv/close/len/closed` | channel operations |
| `Chan::recv_timeout/send_timeout`, `chan_send_timeout`, `chan_select2` | bounded waits and two-channel select (see [`21-typed-sync.md`](21-typed-sync.md)) |
| `atomic_new`, `Atomic::add/get/set`, `Atomic::ok` | atomics (slot-based; `ok()` reports a failed allocation) |
| `Pool::new(workers)`, `.submit(f, arg)`, `.wait()`, `.result(seq)`, `.map(f, lo, hi)`, `.free()` | fixed-size worker pool |
| `cpu_count()` | available cores |

Closures work as task bodies: `pool.map(|x| x * x, 0, 100)`.

### 16.6a `async`

| function | description |
| --- | --- |
| `async_spawn(f, arg)` | run `f(arg)` on a fiber; returns a task handle |
| `await(fd)` | compiler builtin: suspend until descriptor `fd` is readable |
| `yield_now()` | give other tasks a turn |
| `async_run()` | drive the scheduler until all tasks finish |

See [`23-async.md`](23-async.md) for the fiber model and its limits.

### 16.6b `sync`

| type / function | description |
| --- | --- |
| `Mutex::<T>::new(v)`, `.lock()`, `.try_lock()`, `.ok()`, `.free()` | typed mutual exclusion |
| `MutexGuard::<T>::get()/get_mut()/unlock()` | the borrow handed out by `lock` |
| `RwLock::<T>::new(v)`, `.read()/write()/try_read()/try_write()`, `.ok()/free()` | typed reader/writer lock |
| `RwLockReadGuard` / `RwLockWriteGuard`: `get()`, `get_mut()`, `unlock()` | the two read/write guards |

Guards carry the protected `T` in their type and must be released explicitly
with `unlock()` (user-defined `Drop` is not implemented yet). Full semantics in
[`21-typed-sync.md`](21-typed-sync.md).

## 16.6c Go-style C-backed packages

Go-shaped, C-backed packages. See [`24-c-backed-stdlib.md`](24-c-backed-stdlib.md).

| module | surface |
| --- | --- |
| `bufio` | `Reader::from_fd`, `next_line`, `read_line`, `read_bytes`, `buffered`, `close` |
| `process` | `Command::new`, `.arg`, `.output()`, `Output { status, stdout, stderr }` |
| `path` | `join`, `base`, `dir`, `ext`, `clean`, `realpath`, `exists`, `is_dir`, `is_file`, `walk` |
| `time` | `now_s`, `now_ms`, `format(epoch, strftime_layout)` |
| `sort` | `i64`, `f64`, `by_i64`, `reverse_i64` (in-place on slices) |
| `log` | `debug`, `info`, `warn`, `error`, `set_level`, `level` |
| `flag` | `int`, `str`, `bool`, `parse`, `get_i64`, `get_str`, `get_bool` |
| `strings` | `contains`, `has_prefix`, `has_suffix`, `index`, `to_upper`, `to_lower`, `trim`, `replace`, `split`, `join` |
| `csv` | `parse_line`, `parse_line_strict`, `write` |
| `strconv` | `parse_i64`, `parse_f64`, `format_i64`, `format_u64`, `format_f64`, `itoa` |
| `glob` | `match_`, `files` |
| `url` | `parse`, `query_get`, `encode`, `decode`, `Url` fields |
| `container` | `List`: `push_front/back`, `pop_front/back`, `front`, `back`, `len`, `contains`, `remove`, `free`; `Heap`: `push`, `peek`, `pop`, `len`, `free` |

## 16.7 `sys`, `io`, `fs`

`sys` is the POSIX substrate and depends on no other standard module; `io` and
`fs` build on it and return `Result<_, IoError>` from every operation that can
fail.

| module | functions |
| --- | --- |
| `sys` | `errno`, `error_string(code)`, `error_of(code)`, `message(e)`, `read_fd`, `write_fd`, `open_read`, `open_write`, `open_append`, `close_fd`, `file_size`, `path_kind`, `write_str_fd`, `remove_path_status`, `env_get`, `env_has`, `env_or`, `env_set`, `env_unset`, `time_ms`, `time_s`, `mono_ms`, `sleep_ms`, `pid`, `millis_since`, `cwd`, `hostname`, `home_dir`, `temp_dir`, `chdir`, `mkdir`, `remove_path`, `rename_path`, `cpu_count`; `MAX_BYTES` (32 MiB whole-input ceiling) |
| `io` | `read_byte`, `read_line_opt`, `read_line`, `read_line_into`, `read_all`, `write(&[u8])`, `write_err(&[u8])`, `eprint`, `eprintln`, `input(prompt = "")` |
| `fs` | path helpers: `exists`, `is_file`, `is_dir`, `is_symlink`, `file_len`, `read`, `write(path, &[u8])`, `write_str`, `append`, `copy`, `remove`, `remove_dir_all`, `rename`, `list_dir`, `read_dir`, `create_dir`, `create_dir_all`, `metadata`, `permissions`, `set_permissions`, `modified_ms`, `truncate`, `touch`, `symlink`, `hard_link`, `read_link`, `canonicalize`, `open`, `create`, `open_rw`, `open_append`; `File` handles: `read`, `read_to_end`, `write`, `write_str`, `seek`, `tell`, `size`, `truncate`, `sync`, `close`, `fd`; types `Metadata`, `DirEntry`, `FileKind`, constants `MAX_BYTES`, `SEEK_SET/CUR/END` |

Standard input is buffered in an 8 KiB window shared by `read_byte`,
`read_line_opt`, `read_line`, and `read_all`: reading a long file line by line
costs one read syscall per window, not one per byte. `read_line_opt` returns
`Ok(None)` only when EOF occurs before any byte of a new line; `Ok(Some(""))`
represents an actual blank line, and a final unterminated line is returned as
`Some`. `read_line` keeps the older convenience behavior of representing EOF
as an empty string. The reader is process-global, so do not call it
concurrently from several threads.

`IoError` is `Eof`, `Interrupted`, `NotFound`, `Permission`, `IsDir`,
`TooLarge`, or `Other(errno)`. `sys` also exports the errno constants `EINTR`,
`EIO`, `ENOENT`, `EACCES`, and `EISDIR`. Whole-input helpers and whole-file
operations (`io::read_all`, `fs::read`, `fs::write`, `fs::copy`,
`File::read_to_end`) cap data at `fs::MAX_BYTES` / `sys::MAX_BYTES` (32 MiB) and
preserve embedded NUL bytes: an empty file is `Ok("")` and a missing one is
`Err(IoError::NotFound)`. The 8 KiB input window is only a per-read chunk, not a
total-size limit. Stream larger files by repeatedly calling `sys::read_fd` (or
use `bufio::Reader`) so memory stays bounded by your own processing buffers.

```zx
use fs;
use io;
use sys;

fn main() {
    match io::input("name: ") {
        Ok(name) => println("hi " + name),
        Err(e) => io::eprintln("input failed: " + sys::message(e)),
    }

    let data = "hello".as_bytes();
    match fs::write("/tmp/zx_docs_out.txt", data) {
        Ok(n) => println(n),                      // 5
        Err(e) => println(sys::message(e)),
    }
    match fs::remove("/tmp/zx_docs_out.txt") {
        Ok(_) => {}
        Err(e) => println(sys::message(e)),
    }
}
```

`File` is the streaming layer for work that does not fit the whole-file
helpers: `fs::create(path)` opens for reading and writing, and
`seek`/`read`/`write`/`size`/`sync`/`close` drive it. `fs::read_dir` returns
`DirEntry` values whose `kind` comes from `lstat` (a symlink is
`FileKind::Other`), while `fs::metadata` follows links and also reports the
permission bits and modification time. `File` has no destructor yet, so call
`close` when done.

```zx
use fs;

fn main() {
    match fs::create("/tmp/zx_docs_file.txt") {
        Ok(f) => {
            match f.write_str("hello") {
                Ok(_) => {}
                Err(_) => println("write failed"),
            }
            match f.seek(0, fs::SEEK_SET) {
                Ok(_) => {}
                Err(_) => println("seek failed"),
            }
            let mut buf: [u8; 16] = [0; 16];
            match f.read(&mut buf) {
                Ok(n) => println("read", n),
                Err(_) => println("read failed"),
            }
            match f.close() {
                Ok(_) => {}
                Err(_) => println("close failed"),
            }
        }
        Err(_) => println("create failed"),
    }
    match fs::remove("/tmp/zx_docs_file.txt") {
        Ok(_) => {}
        Err(_) => println("remove failed"),
    }
}
```

## 16.8 `fmt`, `text`, `bytes`, `codec`, `math`, `random`, `regex`

`bytes` is the byte-slice counterpart to `text`; it models the most common
operations from Go's `bytes` package without converting binary data to text:

| API | Behavior |
| --- | --- |
| `equal(a, b)` | exact byte equality |
| `compare(a, b)` | unsigned lexicographic comparison (`-1`, `0`, or `1`) |
| `index(hay, needle)`, `last_index(hay, needle)` | first / last byte offset, or `-1` |
| `contains(hay, needle)` | whether the byte sequence occurs |
| `count(hay, needle)` | number of non-overlapping matches |
| `has_prefix(hay, prefix)`, `has_suffix(hay, suffix)` | byte-prefix / suffix tests |

All functions take borrowed `&[u8]`, handle embedded NUL bytes, and return byte
offsets. Empty-needle behavior is explicit in the API comments in
[`std/bytes.zx`](../internal/driver/std/bytes.zx): `index` is `0`, `last_index`
is the haystack length, and `count` is `0`.

| module | functions |
| --- | --- |
| `fmt` | `hex(n, upper)`, `radix(n, base)`, `hex_pad`, `thousands`, `thousands_sep`, `fixed`, `sci`, `percent`, `bytes`, `duration`, `ordinal`, `pad_left/right/center(s, width, fill = ' ')`; the earlier names (`hex_lower`, `hex_upper`, `bin_str`, `oct_str`, `radix_str`, `fixed_point`, `sci_notation`, `percent_str`, `byte_size`, `duration_ms`, `align_left/right/center`) remain as aliases |
| `text` | `to_upper`, `to_lower`, `trim_start/end/strip/trim`, `replace_all`, `replace`, `index_of`, `last_index_of`, `count_occurrences`, `contains`, `starts_with`, `ends_with`, `pad_start`, `pad_end`, `slice_text`, `compare`, `repeat_text`, `join_with`, `join`, `split`, `lines`, `count_lines`, `count_words`, `is_blank`, `is_digits_only`, `is_digit/alpha/alnum/space`, `format_bool`, plus the borrowed search primitives `find_bytes(&[u8], &[u8], from)` and `match_at` |
| `codec` | `hex_encode`, `hex_encode_upper`, `hex_decode`, `base64_encode`, `base64_encode_url`, `base64_decode`, `crc32`, `adler32`, `fnv1a32`, `fnv1a64`, `djb2` (each with a `_hex` form where useful); every encoder and checksum also has a `_bytes(&[u8])` form, and `hex_decode_bytes`/`base64_decode_bytes` return `Result<String, String>` instead of `""` on bad input |
| `math` | `min(max, clamp, abs, sign, gcd, lcm, pow, sqrt, isqrt, log2_floor, popcount, trailing_zeros, leading_zeros, is_pow2, div_floor, mod_floor, div_ceil, sin, cos, tan, hypot, lerp, inverse_lerp, remap, approx_eq, floor, ceil, round, trunc, mean2)` — integer forms take an `i`/`_i` suffix or plain names (`mini`/`min_i`), float forms are unprefixed |
| `random` | `seed_random`, `seed_from_time`, `rand_int(lo, hi)`, `rand_bool`, `rand_float`, `Rng::new` |
| `regex` | `is_valid`, `is_match`, `full_match`, `find`, `find_index`, `match_span`, `replace_first` |

`text`, `codec`, and `html` are written over `&[u8]`: every function lends its
input with `as_bytes()` and scans the slice, so passing a `String` never copies
it, and every encoder/checksum has a `_bytes` twin that takes raw bytes
directly — `codec::hex_encode_bytes(data.as_bytes())` on a file read with
`fs::read` keeps embedded NUL bytes, which a `str` view would have hidden.
Decoding has both spellings: `hex_decode`/`base64_decode` return `""` on bad
input, while `hex_decode_bytes`/`base64_decode_bytes` return
`Result<String, String>` so a caller can tell a bad token from an empty one.

## 16.9 Builtins that are not in a module

| builtin | description |
| --- | --- |
| `print` / `println` | write a value and a newline |
| `len(x)` | length of a string, array, slice, `Vec`, or `HashMap` |
| `arg_count()` / `arg_at(i)` | command-line arguments (`arg_at` returns `String`) |
| `project_dir()` | directory of the entry file, baked into the binary |
| `String::from`, `Vec::new`, `HashMap::new` | container constructors |
| `String::from_bytes(&bytes)` | copy a `&[u8]` / `&Vec<u8>` into an owned `String`; embedded NULs are kept as bytes |
| `s.push_str(a, b, ...)` | append one or more `str` arguments in order (a `String` argument is borrowed) |
| `HashMap::get(key)`, `HashMap::get_mut(key)` | lookup borrowing the slot (`Option<&V>`) or borrowing it mutably to update in place (`Option<&mut V>`, no clone + reinsert) |
| `HashMap::get_str(key: str)`, `HashMap::get_mut_str(key: str)`, `HashMap::contains_str(key: str)` | borrowed-key lookups on `HashMap<String, V>` (no key allocation) |
| `HashMap::keys_vec()`, `HashMap::values_vec()` | snapshot every key or value into a fresh `Vec` (there is no map iterator) |
| `Vec::get(i)`, `Vec::first()`, `Vec::last()` | `Option<&T>` lookups that borrow the slot instead of panicking like `v[i]` |
| `Vec::swap(i, j)` | exchange two elements in place (bounds-checked); moves nothing, so it works for `String` elements too |
| `v.reverse()` | reverse the elements in place (a swap loop, so it works for `String` elements too) |
| `v.index_of(x) -> i64` | index of the first element equal to `x`, or `-1`; elements compare by value — `String` by content, a struct field by field. For `Vec<String>` a `str` needle is accepted and compared in place |
| `v.contains(x) -> bool` | whether any element equals `x` (`index_of(x) >= 0`) |
| `v.fold(init, \|acc, x\| …)` | fold the elements into an owned accumulator; the element parameter may borrow (`\|acc: String, x: &String\| …`), which is how owning elements are folded |
| closures (`\|x\| …`) | see [§15](15-closures.md) |
