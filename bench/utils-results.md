# zxutils vs GNU — 1000000 lines (50830 KiB input)

Machine: Linux x86_64, 2 CPUs, python 3.11.2. Best of 3 timed runs after 1 warmup.

| tool | GNU time | zxutils time | zx/GNU | GNU peak RSS | zx peak RSS | note |
| --- | --- | --- | --- | --- | --- | --- |
| grep | 77.9 ms | 69.6 ms | 0.89 | 2136 KiB | 1368 KiB |  |
| sort | 307.9 ms | 683.4 ms | 2.22 | 115188 KiB | 114876 KiB |  |
| uniq | 139.2 ms | 83.4 ms | 0.60 | 1712 KiB | 920 KiB |  |
| head | 32.1 ms | 35.9 ms | 1.12 | 888 KiB | 880 KiB |  |
| tail -n 10 | 1.4 ms | 1.4 ms | 0.95 | 4 KiB | 4 KiB |  |
| tail half | 44.3 ms | 67.0 ms | 1.51 | 916 KiB | 892 KiB |  |
| wc | 221.5 ms | 109.6 ms | 0.49 | 904 KiB | 4 KiB |  |
| cat | 66.0 ms | 67.4 ms | 1.02 | 1600 KiB | 924 KiB |  |
