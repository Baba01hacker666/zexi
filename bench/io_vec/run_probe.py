#!/usr/bin/env python3
"""Exercise streamed I/O limits and time Vec operations by element type.

The generated inputs live in a temporary directory. The report includes
correctness checks for 8 KiB boundaries, a 40 MiB streamed file, and the
32 MiB read_all ceiling, plus in-process push/traversal timings.
"""
import argparse
import re
import shutil
import statistics
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MAX_BYTES = 32 * 1024 * 1024
IO_SIZES = [0, 1, 8191, 8192, 8193, 1024 * 1024, 40 * 1024 * 1024]


def run(cmd, **kwargs):
    p = subprocess.run(cmd, text=True, capture_output=True, **kwargs)
    if p.returncode:
        raise RuntimeError(f"command failed ({p.returncode}): {' '.join(map(str, cmd))}\n{p.stderr}{p.stdout}")
    return p.stdout.strip()


def compiler(exe):
    if exe:
        return str(Path(exe).resolve())
    go = shutil.which("go")
    if not go:
        raise SystemExit("pass --exe or put Go on PATH so the harness can build zexic")
    out = ROOT / "build/bench/io_vec/zexic"
    out.parent.mkdir(parents=True, exist_ok=True)
    run([go, "build", "-o", str(out), "./cmd/zexic"], cwd=ROOT)
    return str(out)


def write_repeated(path, size, block):
    with open(path, "wb") as f:
        remaining = size
        while remaining:
            n = min(remaining, len(block))
            f.write(block[:n])
            remaining -= n


def parse_stream(output):
    m = re.fullmatch(r"IO (\d+) (\d+) (-?\d+)", output)
    if not m:
        raise RuntimeError(f"unexpected IO output: {output!r}")
    return tuple(map(int, m.groups()))


def timed_stream(binary, path, size, reps):
    expected = size * ord("Z")
    times = []
    for _ in range(reps):
        count, checksum, elapsed = parse_stream(run([binary, "--io", str(path)]))
        if (count, checksum) != (size, expected):
            raise RuntimeError(f"stream mismatch for {size} bytes: got {(count, checksum)}, expected {(size, expected)}")
        times.append(elapsed)
    return statistics.median(times)


def read_all_case(binary, path, expected):
    with open(path, "rb") as f:
        output = run([binary, "--read-all"], stdin=f)
    if output != expected:
        raise RuntimeError(f"read_all mismatch for {path.stat().st_size} bytes: {output!r}, expected {expected!r}")
    return output


def vec_rows(binary, items, reps):
    samples, checksums = {}, {}
    for _ in range(reps):
        output = run([binary, str(items)])
        for line in output.splitlines():
            parts = line.split()
            if len(parts) < 5 or parts[0] != "VEC" or int(parts[2]) != items:
                raise RuntimeError(f"unexpected Vec result: {line!r}")
            name = parts[1]
            if name == "i64_reserved":
                samples.setdefault(name, [[], []])
                samples[name][0].append(int(parts[3]))
                checksum = parts[4]
            else:
                push_ms, walk_ms = int(parts[3]), int(parts[4])
                samples.setdefault(name, [[], []])
                samples[name][0].append(push_ms)
                samples[name][1].append(walk_ms)
                checksum = " ".join(parts[5:])
            if name in checksums and checksums[name] != checksum:
                raise RuntimeError(f"unstable Vec checksum for {name}: {checksum} vs {checksums[name]}")
            checksums[name] = checksum
    medians = {k: (statistics.median(v[0]), statistics.median(v[1]) if v[1] else 0) for k, v in samples.items()}
    return medians, checksums


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--exe", help="path to an already-built zexic")
    ap.add_argument("--cc", default=shutil.which("cc") or "cc", help="C compiler for baseline (default: cc)")
    ap.add_argument("--items", type=int, default=1000000, help="elements per Vec type (default 1000000)")
    ap.add_argument("--reps", type=int, default=3, help="timed runs per case (default 3)")
    args = ap.parse_args()
    if args.items < 1 or args.reps < 1:
        ap.error("--items and --reps must be positive")

    zexic = compiler(args.exe)
    out_dir = ROOT / "build/bench/io_vec"
    out_dir.mkdir(parents=True, exist_ok=True)
    binary = out_dir / "io_vec_zexi"
    c_binary = out_dir / "io_vec_c"
    run([zexic, "build", str(ROOT / "bench/io_vec/io_vec.zx"), "-o", str(binary), "--opt-level=2"])
    run([args.cc, "-std=gnu11", "-O2", "-fwrapv", "-o", str(c_binary), str(ROOT / "bench/io_vec/io_vec.c")])
    binary, c_binary = str(binary), str(c_binary)

    print("IO streaming (8 KiB scratch buffer; sizes larger than it are expected; checksum verified):")
    block = b"Z" * (64 * 1024)
    with tempfile.TemporaryDirectory(prefix="zexi-io-vec-") as td:
        td = Path(td)
        for size in IO_SIZES:
            path = td / f"stream-{size}.bin"
            write_repeated(path, size, block)
            z_ms = timed_stream(binary, path, size, args.reps)
            c_ms = timed_stream(c_binary, path, size, args.reps)
            z_rate = "n/a" if z_ms <= 0 else f"{size / (1024 * 1024) / (z_ms / 1000):.1f} MiB/s"
            c_rate = "n/a" if c_ms <= 0 else f"{size / (1024 * 1024) / (c_ms / 1000):.1f} MiB/s"
            print(f"  {size:>10} bytes  Zexi {z_ms:>5} ms ({z_rate:>10})  C {c_ms:>5} ms ({c_rate:>10})")

        # A 32 MiB collector accepts exactly the limit and rejects one byte more.
        at_limit = td / "read-all-limit.bin"
        over_limit = td / "read-all-over.bin"
        write_repeated(at_limit, MAX_BYTES, block)
        write_repeated(over_limit, MAX_BYTES + 1, block)
        print("read_all bounded collector (both implementations):")
        for label, candidate in (("Zexi", binary), ("C", c_binary)):
            read_all_case(candidate, at_limit, f"READ_ALL OK {MAX_BYTES}")
            read_all_case(candidate, over_limit, "READ_ALL TOO_LARGE")
            print(f"  {label}: exact limit accepted; limit + 1 rejected")

    print(f"Vec push + traversal (items={args.items}; in-process median ms):")
    z_rows, z_checks = vec_rows(binary, args.items, args.reps)
    c_rows, c_checks = vec_rows(c_binary, args.items, args.reps)
    if z_checks != c_checks:
        raise RuntimeError(f"Zexi/C Vec checksums differ: {z_checks} vs {c_checks}")
    print("  type       Zexi push/walk      C push/walk")
    for name in ("u8", "i64", "f64", "bool", "String", "Sample"):
        zp, zw = z_rows[name]
        cp, cw = c_rows[name]
        print(f"  {name:<8} {zp:>5}/{zw:<5} ms      {cp:>5}/{cw:<5} ms")
    print(f"  i64 reserved push  Zexi {z_rows['i64_reserved'][0]} ms; C {c_rows['i64_reserved'][0]} ms")
    print("  Note: Vec<String> includes per-element string allocation; reserved i64 compares append without growth.")


if __name__ == "__main__":
    main()
