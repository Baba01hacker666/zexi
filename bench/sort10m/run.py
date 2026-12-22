#!/usr/bin/env python3
"""10M-integer sort: C vs Zexi. Run from anywhere: python3 bench/sort10m/run.py

Builds sort10m.c, sort10m.zx and sort10m_slice.zx with identical C flags, runs
every (flags, mode, implementation) `--reps` times in shuffled order, checks
that all of them print the same line, and writes results.md next to itself."""
import argparse
import os
import platform
import random
import statistics
import subprocess
import time

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
OUT = os.path.join(ROOT, "build", "sort10m")
MODES = ["radix", "count", "quick", "qsort"]
IMPLS = ["C", "Zexi Vec", "Zexi slice"]
CONFIGS = {"-O2": [], "-O3 -march=native": ["-march=native"]}
NAMES = {"radix": "radix sort", "count": "counting sort",
         "quick": "quicksort", "qsort": "libc qsort"}


def build(zexic, label, extra):
    tag = "o3" if extra else "o2"
    level = "-O3" if extra else "-O2"
    cc = os.path.join(OUT, "cc_" + tag)
    with open(cc, "w") as f:
        f.write('#!/bin/sh\nexec cc "$@" %s\n' % " ".join(extra))
    os.chmod(cc, 0o755)
    bins = {"C": os.path.join(OUT, "c_" + tag)}
    subprocess.run([cc, "-std=gnu11", level, "-fwrapv", "-ffunction-sections",
                    "-fdata-sections", os.path.join(HERE, "sort10m.c"),
                    "-o", bins["C"], "-Wl,--gc-sections"], check=True)
    for impl, src in [("Zexi Vec", "sort10m.zx"), ("Zexi slice", "sort10m_slice.zx")]:
        bins[impl] = os.path.join(OUT, src[:-3] + "_" + tag)
        subprocess.run([zexic, "build", os.path.join(HERE, src), level,
                        "--cc=" + cc, "-o", bins[impl]], check=True,
                       stdout=subprocess.DEVNULL)
    return bins


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--reps", type=int, default=15)
    args = ap.parse_args()
    os.makedirs(OUT, exist_ok=True)
    zexic = os.path.join(OUT, "zexic")
    subprocess.run(["go", "build", "-o", zexic, "./cmd/zexic"], cwd=ROOT, check=True)
    bins = {label: build(zexic, label, extra) for label, extra in CONFIGS.items()}

    jobs = [(c, m, i) for c in CONFIGS for m in MODES for i in IMPLS]
    samples = {j: [] for j in jobs}
    expected = None
    for rep in range(args.reps):
        random.shuffle(jobs)
        for job in jobs:
            config, mode, impl = job
            t0 = time.perf_counter()
            p = subprocess.run([bins[config][impl], mode], capture_output=True,
                               text=True, check=True)
            wall = (time.perf_counter() - t0) * 1e3
            expected = expected or p.stdout
            if p.stdout != expected:
                raise SystemExit("output mismatch %r: %r vs %r" % (job, p.stdout, expected))
            gen, sort = (int(x) / 1e6 for x in p.stderr.split())
            samples[job].append((gen, sort, wall))
        print("rep %d/%d" % (rep + 1, args.reps), flush=True)

    def med(job, k):
        return statistics.median(s[k] for s in samples[job])

    cc = subprocess.run(["cc", "--version"], capture_output=True, text=True).stdout.split("\n")[0]
    lines = ["# Sorting 10,000,000 random integers (1..10,000,000): C vs Zexi", "",
             "%s, %s, %d CPUs, %s. Median of %d runs, milliseconds; lower is better."
             % (time.strftime("%Y-%m-%d"), platform.machine(), os.cpu_count(), cc, args.reps),
             "All runs printed the same result: `%s`." % expected.strip(), "",
             "- **C**: `sort10m.c`.",
             "- **Zexi Vec**: `sort10m.zx`, the straightforward version using `Vec<i32>`.",
             "- **Zexi slice**: `sort10m_slice.zx`, hot functions take `&[i32]` / `&mut [i32]`.",
             "- Percentages are relative to C with the same flags and algorithm "
             "(negative = faster than C)."]
    for k, title in [(1, "Sort time"), (2, "Whole process (generate + sort + verify)")]:
        for config in CONFIGS:
            lines += ["", "## %s, `%s`" % (title, config), "",
                      "| algorithm | C | Zexi Vec | Zexi slice |", "| --- | --- | --- | --- |"]
            for mode in MODES:
                base = med((config, mode, "C"), k)
                cells = ["%.0f" % base] + [
                    "%.0f (%+.0f%%)" % (med((config, mode, i), k),
                                        (med((config, mode, i), k) / base - 1) * 100)
                    for i in IMPLS[1:]]
                lines.append("| %s | %s |" % (NAMES[mode], " | ".join(cells)))
    lines += ["", "## Number generation, median across all modes", "",
              "| flags | C | Zexi Vec | Zexi slice |", "| --- | --- | --- | --- |"]
    for config in CONFIGS:
        cells = ["%.0f" % statistics.median(s[0] for m in MODES for s in samples[(config, m, i)])
                 for i in IMPLS]
        lines.append("| `%s` | %s |" % (config, " | ".join(cells)))
    lines += ["", "## Sort time range (fastest to slowest run)", "",
              "| flags | algorithm | C | Zexi Vec | Zexi slice |", "| --- | --- | --- | --- | --- |"]
    for config in CONFIGS:
        for mode in MODES:
            cells = ["%.0f–%.0f" % (min(s[1] for s in samples[(config, mode, i)]),
                                    max(s[1] for s in samples[(config, mode, i)]))
                     for i in IMPLS]
            lines.append("| `%s` | %s | %s |" % (config, NAMES[mode], " | ".join(cells)))
    with open(os.path.join(HERE, "results.md"), "w") as f:
        f.write("\n".join(lines) + "\n")
    print("\n".join(lines))


if __name__ == "__main__":
    main()
