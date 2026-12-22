# 10M integer sort: C vs Zexi

```sh
python3 bench/sort10m/run.py             # 15 reps, about 5 minutes on 2 cores
python3 bench/sort10m/run.py --reps 5    # quicker, noisier
```

Numbers are in [`results.md`](results.md).

## Why Zexi trails on quicksort and counting sort

A one-off diagnostic (not part of `run.py`): emit the C for both Zexi programs,
make `zx_bounds` return its index without checking, and build with `-O2`.
Median of 7 runs, sort time in ms, measured 2026-12-22 on the same 2-core VM:

| algorithm | C | Zexi Vec | Zexi Vec, no checks | Zexi slice | Zexi slice, no checks |
| --- | --- | --- | --- | --- | --- |
| quicksort | 888 | 1089 | 887 | 1129 | 882 |
| counting sort | 184 | 257 | 197 | 257 | 196 |
| radix sort | 163 | 204 | 205 | 168 | 190 |

So on quicksort and counting sort the gap is mostly or entirely bounds checks.
The C backend only elides them for fixed arrays and shared slices driven by
`for i in 0..len`, which these data-dependent indices do not fit. The radix
rows do not follow that pattern: there the slice version matters, not the checks.
