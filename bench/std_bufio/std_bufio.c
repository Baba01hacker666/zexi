/* bench/std_bufio/std_bufio.c — the same benchmark with stdio's getline,
   copying each line into a fresh string as the Zexi program owns it. */
#define _POSIX_C_SOURCE 200809L
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/types.h>

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    const char *path = "/tmp/zexi_bench_std_bufio_c.txt";
    FILE *f = fopen(path, "w");
    if (!f) return 1;
    for (int i = 0; i < 100000; i++) fprintf(f, "line %d of the benchmark input file\n", i * 37);
    fclose(f);
    int64_t sum = 0;
    char *buf = NULL;
    size_t cap = 0;
    for (int64_t pass = 0; pass < 10 * scale; pass++) {
        f = fopen(path, "r");
        if (!f) return 1;
        ssize_t n;
        while ((n = getline(&buf, &cap, f)) > 0) {
            if (buf[n - 1] == '\n') n--;
            if (n == 0) break;
            char *line = malloc((size_t)n + 1);
            memcpy(line, buf, (size_t)n);
            line[n] = 0;
            sum += (int64_t)n + (unsigned char)line[5];
            free(line);
        }
        fclose(f);
    }
    free(buf);
    printf("std_bufio %lld %lld\n", (long long)scale, (long long)sum);
    return 0;
}
