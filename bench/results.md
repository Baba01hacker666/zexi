# Zexi benchmarks

generated 2026-12-24 15:57 · Linux x86_64 · 6.18.66+
cc: cc (Ubuntu 13.3.0-6ubuntu2~24.04.2) 13.3.0
rustc: /usr/bin/rustc

Whole-process wall time and peak RSS (VmHWM sampled while the process runs), best of 15 timed runs after 1 warmup run(s). Sizes are scale factors passed as argv[1]. `zexi/C` and `zexi/Rust` are Zexi's time over the other's: above 1.0 means Zexi was slower. Each row's implementations print the same checksum; a row that does not is marked, not ranked.

| benchmark | size | zexi | C | Rust | zexi/C | zexi/Rust | zexi RSS | C RSS | Rust RSS | note |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| fib | 1 | 384.6 ms | 357.5 ms | — | 1.08 | — | 1428 KiB | 1776 KiB | — |  |
| fib | 4 | 998.4 ms | 926.6 ms | — | 1.08 | — | 1432 KiB | 1428 KiB | — |  |
| loops | 1 | 119.0 ms | 120.8 ms | — | 0.99 | — | 1756 KiB | 1428 KiB | — |  |
| loops | 4 | 475.0 ms | 473.9 ms | — | 1.00 | — | 1680 KiB | 1428 KiB | — |  |
| sort | 1 | 225.0 ms | 198.6 ms | — | 1.13 | — | 4880 KiB | 4548 KiB | — |  |
| sort | 4 | 901.7 ms | 807.8 ms | — | 1.12 | — | 4816 KiB | 4552 KiB | — |  |
| matmul | 1 | 150.5 ms | 152.6 ms | — | 0.99 | — | 3316 KiB | 2968 KiB | — |  |
| matmul | 4 | 613.2 ms | 607.1 ms | — | 1.01 | — | 3288 KiB | 2964 KiB | — |  |
| strbuild | 1 | 76.0 ms | 133.0 ms | — | 0.57 | — | 10972 KiB | 11064 KiB | — |  |
| strbuild | 4 | 322.2 ms | 557.3 ms | — | 0.58 | — | 41260 KiB | 41304 KiB | — |  |
| match | 1 | 123.7 ms | 123.7 ms | — | 1.00 | — | 1704 KiB | 1752 KiB | — |  |
| match | 4 | 496.0 ms | 497.2 ms | — | 1.00 | — | 1436 KiB | 1700 KiB | — |  |
| bounds | 1 | 19.5 ms | 15.3 ms | — | 1.27 | — | 5524 KiB | 5520 KiB | — |  |
| bounds | 4 | 60.2 ms | 45.9 ms | — | 1.31 | — | 5524 KiB | 5524 KiB | — |  |
| std_strings | 1 | 71.6 ms | 61.7 ms | — | 1.16 | — | 1732 KiB | 1776 KiB | — |  |
| std_strings | 4 | 287.2 ms | 242.5 ms | — | 1.18 | — | 1532 KiB | 1760 KiB | — |  |
| std_text | 1 | 294.1 ms | 193.3 ms | — | 1.52 | — | 6144 KiB | 4032 KiB | — |  |
| std_text | 4 | 1171.2 ms | 762.7 ms | — | 1.54 | — | 6144 KiB | 4124 KiB | — |  |
| std_codec | 1 | 47.8 ms | 47.6 ms | — | 1.00 | — | 2816 KiB | 3076 KiB | — |  |
| std_codec | 4 | 183.6 ms | 184.1 ms | — | 1.00 | — | 2812 KiB | 3072 KiB | — |  |
| std_html | 1 | 98.3 ms | 84.0 ms | — | 1.17 | — | 1704 KiB | 1672 KiB | — |  |
| std_html | 4 | 393.5 ms | 334.2 ms | — | 1.18 | — | 1812 KiB | 1668 KiB | — |  |
| std_math_int | 1 | 159.4 ms | 117.1 ms | — | 1.36 | — | 1696 KiB | 1728 KiB | — |  |
| std_math_int | 4 | 641.1 ms | 466.6 ms | — | 1.37 | — | 1436 KiB | 1976 KiB | — |  |
| std_math_float | 1 | 108.4 ms | 56.0 ms | — | 1.94 | — | 1440 KiB | 1960 KiB | — |  |
| std_math_float | 4 | 431.2 ms | 220.2 ms | — | 1.96 | — | 1792 KiB | 1960 KiB | — |  |
| std_hashmap | 1 | 189.9 ms | 165.2 ms | — | 1.15 | — | 4228 KiB | 3872 KiB | — |  |
| std_hashmap | 4 | 712.0 ms | 646.9 ms | — | 1.10 | — | 4252 KiB | 3872 KiB | — |  |
| std_json | 1 | 168.3 ms | 137.2 ms | — | 1.23 | — | 6040 KiB | 5884 KiB | — |  |
| std_json | 4 | 672.2 ms | 546.0 ms | — | 1.23 | — | 6060 KiB | 5900 KiB | — |  |
| std_csv | 1 | 97.0 ms | 106.4 ms | — | 0.91 | — | 1460 KiB | 1720 KiB | — |  |
| std_csv | 4 | 389.0 ms | 423.9 ms | — | 0.92 | — | 1728 KiB | 1760 KiB | — |  |
| std_conv | 1 | 317.8 ms | 292.0 ms | — | 1.09 | — | 1728 KiB | 1740 KiB | — |  |
| std_conv | 4 | 1281.8 ms | 1192.5 ms | — | 1.07 | — | 1800 KiB | 1736 KiB | — |  |
| std_path_url | 1 | 17.3 ms | 13.3 ms | — | 1.30 | — | 1564 KiB | 1436 KiB | — |  |
| std_path_url | 4 | 64.0 ms | 48.4 ms | — | 1.32 | — | 1772 KiB | 1688 KiB | — |  |
| std_bufio | 1 | 66.3 ms | 85.8 ms | — | 0.77 | — | 5736 KiB | 1728 KiB | — |  |
| std_bufio | 4 | 241.0 ms | 295.3 ms | — | 0.82 | — | 5664 KiB | 1720 KiB | — |  |
| std_sort | 1 | 250.7 ms | 219.9 ms | — | 1.14 | — | 4552 KiB | 4060 KiB | — |  |
| std_sort | 4 | 998.2 ms | 881.2 ms | — | 1.13 | — | 4560 KiB | 4028 KiB | — |  |
