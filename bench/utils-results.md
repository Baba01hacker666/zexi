# zxutils vs GNU — 1000000 lines (50830 KiB input)

Machine: Linux x86_64, 2 CPUs, python 3.11.2. Best of 3 timed runs after 1 warmup.

| tool | GNU time | zxutils time | zx/GNU | GNU peak RSS | zx peak RSS | note |
| --- | --- | --- | --- | --- | --- | --- |
| grep | 71.2 ms | 71.6 ms | 1.00 | 2068 KiB | 928 KiB |  |
| sort | 258.0 ms | 348.7 ms | 1.35 | 115164 KiB | 115360 KiB |  |
| uniq | 110.4 ms | 68.5 ms | 0.62 | 1752 KiB | 1280 KiB |  |
| head | 33.5 ms | 33.2 ms | 0.99 | 904 KiB | 904 KiB |  |
| tail -n 10 | 1.0 ms | 0.9 ms | 0.90 | 4 KiB | 4 KiB |  |
| tail half | 46.5 ms | 70.4 ms | 1.51 | 888 KiB | 1352 KiB |  |
| wc | 199.5 ms | 107.7 ms | 0.54 | 4 KiB | 4 KiB |  |
| cat | 64.0 ms | 74.1 ms | 1.16 | 1640 KiB | 1228 KiB |  |
