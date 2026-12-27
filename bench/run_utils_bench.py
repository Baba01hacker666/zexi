#!/usr/bin/env python3
"""Line-tool benchmark: zxutils (Zexi) against the GNU tools they imitate.

Generates a deterministic text file, builds examples/zxutils with zexic, and
runs each tool on the same input. Like run_bench.py, a row is only ranked when
both implementations print the same bytes (compared by hash), and every
figure is best-of-N whole-process wall time with peak RSS sampled from
/proc/<pid>/status (VmHWM) while the process runs.

    python3 bench/run_utils_bench.py                    # 1M lines, 3 timed runs
    python3 bench/run_utils_bench.py --lines 200000     # smaller input
    python3 bench/run_utils_bench.py --zexic ./zexic    # prebuilt compiler
"""
import argparse
import hashlib
import os
import platform
import random
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WORDS = ["alpha", "beta", "gamma", "delta", "zeta", "omega", "sigma",
         "kappa", "lambda", "theta", "error", "warn", "info", "debug"]


def make_input(path, lines, seed=1):
    rnd = random.Random(seed)
    with open(path, "w") as f:
        for _ in range(lines):
            n = rnd.randint(3, 9)
            f.write(" ".join(rnd.choice(WORDS) + str(rnd.randint(0, 999))
                             for _ in range(n)) + "\n")


def peak_kib(pid):
    try:
        with open(f"/proc/{pid}/status") as f:
            for line in f:
                if line.startswith("VmHWM:"):
                    return int(line.split()[1])
    except OSError:
        pass
    return 0


def run_once(cmd, stdin_path, normalize=False):
    stdin = open(stdin_path, "rb") if stdin_path else subprocess.DEVNULL
    t0 = time.perf_counter()
    p = subprocess.Popen(cmd, stdin=stdin, stdout=subprocess.PIPE,
                         stderr=subprocess.DEVNULL)
    peak, digest, size = 0, hashlib.sha256(), 0
    collected = []
    while True:
        peak = max(peak, peak_kib(p.pid))
        chunk = p.stdout.read1(1 << 20) if hasattr(p.stdout, "read1") else p.stdout.read(1 << 20)
        if not chunk:
            break
        if normalize:
            collected.append(chunk)
        else:
            digest.update(chunk)
        size += len(chunk)
    p.wait()
    dt = time.perf_counter() - t0
    if stdin_path:
        stdin.close()
    if normalize:
        # `wc` pads its columns differently in GNU and zxutils; compare the counts.
        digest.update(b" ".join(b"".join(collected).split()))
    return dt, peak, digest.hexdigest()[:12], size, p.returncode


def measure(cmd, stdin_path, reps, normalize=False):
    run_once(cmd, stdin_path, normalize)  # untimed warmup
    best, peak, out = None, 0, None
    for _ in range(reps):
        dt, rss, digest, size, rc = run_once(cmd, stdin_path, normalize)
        best = dt if best is None else min(best, dt)
        peak = max(peak, rss)
        out = (digest, rc)
    return best, peak, out


def gnu_available(name):
    return shutil.which(name) is not None


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--lines", type=int, default=1000000)
    ap.add_argument("--reps", type=int, default=3)
    ap.add_argument("--zexic", default=None, help="prebuilt zexic compiler")
    ap.add_argument("--only", default="", help="comma-separated tool names")
    args = ap.parse_args()

    work = tempfile.mkdtemp(prefix="zxutils-bench-")
    try:
        data = os.path.join(work, "input.txt")
        make_input(data, args.lines)
        zexic = args.zexic
        if zexic is None:
            zexic = os.path.join(work, "zexic")
            subprocess.check_call(["go", "build", "-o", zexic, "./cmd/zexic"], cwd=ROOT)
        tool = os.path.join(work, "zx")
        subprocess.check_call([zexic, "build", os.path.join(ROOT, "examples", "zxutils"), "-o", tool],
                              stdout=subprocess.DEVNULL)

        n = args.lines
        cases = [
            # name, GNU argv, zexi argv, stdin file
            ("grep", ["grep", "-F", "error", data], [tool, "grep", "error", data], None),
            ("sort", ["sort", data], [tool, "sort", data], None),
            ("uniq", ["uniq", data], [tool, "uniq", data], None),
            ("head", ["head", "-n", str(n // 2), data], [tool, "head", "-n", str(n // 2), data], None),
            ("tail -n 10", ["tail", "-n", "10", data], [tool, "tail", "-n", "10", data], None),
            ("tail half", ["tail", "-n", str(n // 2), data], [tool, "tail", "-n", str(n // 2), data], None),
            ("wc", ["wc", data], [tool, "wc", data], None),
            ("cat", ["cat", data], [tool, "cat", data], None),
        ]
        only = {s for s in args.only.split(",") if s}
        rows = []
        for name, gnu, zx, stdin in cases:
            if only and name.split()[0] not in only:
                continue
            if not gnu_available(gnu[0]):
                rows.append((name, None, None, "GNU tool missing"))
                continue
            norm = name == "wc"
            gt, gr, gout = measure(gnu, stdin, args.reps, norm)
            zt, zr, zout = measure(zx, stdin, args.reps, norm)
            if gout != zout:
                rows.append((name, (gt, gr), (zt, zr), "OUTPUT DIFFERS: not ranked"))
            else:
                rows.append((name, (gt, gr), (zt, zr), ""))

        print(f"# zxutils vs GNU — {n} lines ({os.path.getsize(data)//1024} KiB input)")
        print()
        print(f"Machine: {platform.system()} {platform.machine()}, {os.cpu_count()} CPUs, "
              f"python {platform.python_version()}. Best of {args.reps} timed runs after 1 warmup.")
        print()
        print("| tool | GNU time | zxutils time | zx/GNU | GNU peak RSS | zx peak RSS | note |")
        print("| --- | --- | --- | --- | --- | --- | --- |")
        for name, g, z, note in rows:
            if g is None:
                print(f"| {name} | — | — | — | — | — | {note} |")
                continue
            ratio = f"{z[0] / g[0]:.2f}" if g[0] else "—"
            print(f"| {name} | {g[0]*1000:.1f} ms | {z[0]*1000:.1f} ms | {ratio} | "
                  f"{g[1]} KiB | {z[1]} KiB | {note} |")
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
