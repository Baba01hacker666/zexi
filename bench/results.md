# Zexi benchmarks

generated 2026-12-24 11:33 · Linux x86_64 · 6.1.158+
cc: cc (Debian 12.2.0-14+deb12u1) 12.2.0

Whole-process wall time and peak RSS (VmHWM sampled while the process runs), best of 15 timed runs after 1 warmup run(s). Sizes are scale factors passed as argv[1]. `zexi/C` and `zexi/Rust` are Zexi's time over the other's: above 1.0 means Zexi was slower. Each row's implementations print the same checksum; a row that does not is marked, not ranked.

| benchmark | size | zexi | C | Rust | zexi/C | zexi/Rust | zexi RSS | C RSS | Rust RSS | note |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| fib | 1 | 223.0 ms | 207.3 ms | — | 1.08 | — | 896 KiB | 916 KiB | — |  |
| fib | 4 | 558.2 ms | 531.9 ms | — | 1.05 | — | 916 KiB | 924 KiB | — |  |
| loops | 1 | 95.4 ms | 95.1 ms | — | 1.00 | — | 924 KiB | 924 KiB | — |  |
| loops | 4 | 375.7 ms | 378.0 ms | — | 0.99 | — | 920 KiB | 1588 KiB | — |  |
| sort | 1 | 151.3 ms | 138.5 ms | — | 1.09 | — | 4068 KiB | 4608 KiB | — |  |
| sort | 4 | 594.8 ms | 538.7 ms | — | 1.10 | — | 4136 KiB | 4060 KiB | — |  |
| matmul | 1 | 98.0 ms | 98.8 ms | — | 0.99 | — | 2552 KiB | 2628 KiB | — |  |
| matmul | 4 | 404.9 ms | 392.2 ms | — | 1.03 | — | 3024 KiB | 2624 KiB | — |  |
| strbuild | 1 | 60.1 ms | 101.0 ms | — | 0.59 | — | 10420 KiB | 10832 KiB | — |  |
| strbuild | 4 | 243.7 ms | 404.9 ms | — | 0.60 | — | 40732 KiB | 40944 KiB | — |  |
| match | 1 | 104.5 ms | 100.3 ms | — | 1.04 | — | 916 KiB | 924 KiB | — |  |
| match | 4 | 405.2 ms | 410.6 ms | — | 0.99 | — | 920 KiB | 920 KiB | — |  |
| bounds | 1 | 12.8 ms | 12.7 ms | — | 1.01 | — | 5196 KiB | 5128 KiB | — |  |
| bounds | 4 | 41.1 ms | 40.9 ms | — | 1.00 | — | 5196 KiB | 5136 KiB | — |  |
| std_strings | 1 | 44.2 ms | 35.2 ms | — | 1.26 | — | 896 KiB | 928 KiB | — |  |
| std_strings | 4 | 166.8 ms | 129.6 ms | — | 1.29 | — | 912 KiB | 908 KiB | — |  |
| std_text | 1 | 178.4 ms | 127.1 ms | — | 1.40 | — | 5940 KiB | 3600 KiB | — |  |
| std_text | 4 | 682.7 ms | 508.2 ms | — | 1.34 | — | 5936 KiB | 3604 KiB | — |  |
| std_codec | 1 | 30.4 ms | 31.2 ms | — | 0.98 | — | 2576 KiB | 2788 KiB | — |  |
| std_codec | 4 | 113.0 ms | 122.3 ms | — | 0.92 | — | 2580 KiB | 2784 KiB | — |  |
| std_html | 1 | 62.5 ms | 52.9 ms | — | 1.18 | — | 928 KiB | 920 KiB | — |  |
| std_html | 4 | 264.9 ms | 204.7 ms | — | 1.29 | — | 924 KiB | 924 KiB | — |  |
| std_math_int | 1 | 66.5 ms | 46.4 ms | — | 1.43 | — | 924 KiB | 1200 KiB | — |  |
| std_math_int | 4 | 264.7 ms | 184.7 ms | — | 1.43 | — | 920 KiB | 1204 KiB | — |  |
| std_math_float | 1 | 62.9 ms | 36.0 ms | — | 1.75 | — | 924 KiB | 2268 KiB | — |  |
| std_math_float | 4 | 246.4 ms | 137.7 ms | — | 1.79 | — | 924 KiB | 1204 KiB | — |  |
| std_hashmap | 1 | 244.4 ms | 107.2 ms | — | 2.28 | — | 4104 KiB | 3616 KiB | — |  |
| std_hashmap | 4 | 897.5 ms | 397.6 ms | — | 2.26 | — | 4100 KiB | 3616 KiB | — |  |
| std_json | 1 | 173.0 ms | 77.3 ms | — | 2.24 | — | 9384 KiB | 5524 KiB | — |  |
| std_json | 4 | 659.8 ms | 301.2 ms | — | 2.19 | — | 9380 KiB | 5524 KiB | — |  |
| std_csv | 1 | 58.1 ms | 64.4 ms | — | 0.90 | — | 924 KiB | 908 KiB | — |  |
| std_csv | 4 | 227.3 ms | 255.4 ms | — | 0.89 | — | 924 KiB | 920 KiB | — |  |
| std_conv | 1 | 195.4 ms | 186.1 ms | — | 1.05 | — | 920 KiB | 928 KiB | — |  |
| std_conv | 4 | 790.7 ms | 740.0 ms | — | 1.07 | — | 900 KiB | 924 KiB | — |  |
| std_path_url | 1 | 10.4 ms | 8.3 ms | — | 1.24 | — | 924 KiB | 924 KiB | — |  |
| std_path_url | 4 | 36.8 ms | 29.6 ms | — | 1.24 | — | 1492 KiB | 924 KiB | — |  |
| std_bufio | 1 | 40.0 ms | 52.4 ms | — | 0.76 | — | 5244 KiB | 908 KiB | — |  |
| std_bufio | 4 | 125.0 ms | 157.8 ms | — | 0.79 | — | 5244 KiB | 916 KiB | — |  |
| std_sort | 1 | 188.8 ms | 168.8 ms | — | 1.12 | — | 4412 KiB | 3612 KiB | — |  |
| std_sort | 4 | 747.1 ms | 671.6 ms | — | 1.11 | — | 4484 KiB | 3932 KiB | — |  |
