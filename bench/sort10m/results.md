# Sorting 10,000,000 random integers (1..10,000,000): C vs Zexi

2026-12-22, x86_64, 2 CPUs, cc (Debian 12.2.0-14+deb12u1) 12.2.0. Median of 15 runs, milliseconds; lower is better.
All runs printed the same result: `first 4 last 10000000 hash 9040838843663014125`.

- **C**: `sort10m.c`.
- **Zexi Vec**: `sort10m.zx`, the straightforward version using `Vec<i32>`.
- **Zexi slice**: `sort10m_slice.zx`, hot functions take `&[i32]` / `&mut [i32]`.
- Percentages are relative to C with the same flags and algorithm (negative = faster than C).

## Sort time, `-O2`

| algorithm | C | Zexi Vec | Zexi slice |
| --- | --- | --- | --- |
| radix sort | 173 | 214 (+24%) | 170 (-1%) |
| counting sort | 170 | 233 (+37%) | 215 (+27%) |
| quicksort | 863 | 1092 (+27%) | 1134 (+31%) |
| libc qsort | 1584 | 1564 (-1%) | 1602 (+1%) |

## Sort time, `-O3 -march=native`

| algorithm | C | Zexi Vec | Zexi slice |
| --- | --- | --- | --- |
| radix sort | 176 | 202 (+15%) | 164 (-7%) |
| counting sort | 178 | 231 (+30%) | 218 (+22%) |
| quicksort | 860 | 1103 (+28%) | 1109 (+29%) |
| libc qsort | 1546 | 1559 (+1%) | 1559 (+1%) |

## Whole process (generate + sort + verify), `-O2`

| algorithm | C | Zexi Vec | Zexi slice |
| --- | --- | --- | --- |
| radix sort | 227 | 281 (+24%) | 226 (-0%) |
| counting sort | 227 | 300 (+32%) | 272 (+20%) |
| quicksort | 915 | 1157 (+27%) | 1190 (+30%) |
| libc qsort | 1639 | 1632 (-0%) | 1657 (+1%) |

## Whole process (generate + sort + verify), `-O3 -march=native`

| algorithm | C | Zexi Vec | Zexi slice |
| --- | --- | --- | --- |
| radix sort | 232 | 264 (+14%) | 219 (-6%) |
| counting sort | 233 | 294 (+26%) | 276 (+18%) |
| quicksort | 914 | 1165 (+27%) | 1168 (+28%) |
| libc qsort | 1599 | 1623 (+1%) | 1613 (+1%) |

## Number generation, median across all modes

| flags | C | Zexi Vec | Zexi slice |
| --- | --- | --- | --- |
| `-O2` | 38 | 49 | 39 |
| `-O3 -march=native` | 39 | 44 | 39 |

## Sort time range (fastest to slowest run)

| flags | algorithm | C | Zexi Vec | Zexi slice |
| --- | --- | --- | --- | --- |
| `-O2` | radix sort | 157–264 | 202–235 | 160–219 |
| `-O2` | counting sort | 160–224 | 215–279 | 200–268 |
| `-O2` | quicksort | 848–895 | 1074–1159 | 1091–1212 |
| `-O2` | libc qsort | 1524–1655 | 1525–1673 | 1555–1675 |
| `-O3 -march=native` | radix sort | 164–201 | 193–285 | 155–216 |
| `-O3 -march=native` | counting sort | 172–205 | 208–309 | 196–282 |
| `-O3 -march=native` | quicksort | 854–920 | 1080–1216 | 1085–1260 |
| `-O3 -march=native` | libc qsort | 1516–1619 | 1528–1693 | 1519–1621 |
