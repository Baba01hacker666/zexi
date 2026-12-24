/* bench/std_sort/std_sort.c — the same benchmark with qsort. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static int cmp_asc(const void *a, const void *b) {
    int64_t x = *(const int64_t *)a, y = *(const int64_t *)b;
    return (x > y) - (x < y);
}

static int cmp_desc(const void *a, const void *b) { return cmp_asc(b, a); }

static int cmp_str(const void *a, const void *b) {
    return strcmp(*(char *const *)a, *(char *const *)b);
}

static uint64_t next(uint64_t *x) {
    *x = *x * 6364136223846793005u + 1442695040888963407u;
    return *x;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    uint64_t x = 12345, h = 0;
    int64_t *a = malloc(100000 * sizeof *a);
    char **names = malloc(20000 * sizeof *names);
    for (int64_t pass = 0; pass < 6 * scale; pass++) {
        for (int i = 0; i < 100000; i++) a[i] = (int64_t)(next(&x) >> 20);
        qsort(a, 100000, sizeof *a, cmp_asc);
        h = mix(h, (uint64_t)a[0]);
        h = mix(h, (uint64_t)a[50000]);
        for (int i = 0; i < 100000; i++) a[i] = (int64_t)(next(&x) >> 20);
        qsort(a, 100000, sizeof *a, cmp_desc);
        h = mix(h, (uint64_t)a[0]);
        h = mix(h, (uint64_t)a[50000]);
        for (int i = 0; i < 20000; i++) {
            char tmp[40];
            snprintf(tmp, sizeof tmp, "name-%lld", (long long)(next(&x) >> 40));
            names[i] = strdup(tmp);
        }
        qsort(names, 20000, sizeof *names, cmp_str);
        for (int k = 0; k < 20000; k += 997) {
            size_t n = strlen(names[k]);
            h = mix(h, n);
            h = mix(h, (unsigned char)names[k][n - 1]);
        }
        for (int i = 0; i < 20000; i++) free(names[i]);
    }
    printf("std_sort %lld %llu\n", (long long)scale, (unsigned long long)h);
    free(a);
    free(names);
    return 0;
}
