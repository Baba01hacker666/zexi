/* bench/sort10m/sort10m.c - 10M random integers in 1..10M, sorted ascending.
   Usage: sort10m <quick|radix|count|qsort>. The Zexi twin is sort10m.zx: same
   generator, same algorithms, same stdout. Timings go to stderr. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#define N 10000000
#define MAXV 10000000

static int64_t now_ns(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}

static void generate(int32_t *a) {
    uint64_t x = UINT64_C(88172645463325252);
    for (int64_t i = 0; i < N; i++) {
        x ^= x >> 12;
        x ^= x << 25;
        x ^= x >> 27;
        a[i] = (int32_t)((x * UINT64_C(6364136223846793005)) >> 33) % MAXV + 1;
    }
}

static void insertion(int32_t *a, int64_t lo, int64_t hi) {
    for (int64_t i = lo + 1; i <= hi; i++) {
        int32_t v = a[i];
        int64_t j = i - 1;
        while (j >= lo && a[j] > v) {
            a[j + 1] = a[j];
            j--;
        }
        a[j + 1] = v;
    }
}

static void quicksort(int32_t *a, int64_t lo, int64_t hi) {
    while (hi - lo > 16) {
        int64_t mid = lo + (hi - lo) / 2;
        int32_t x = a[lo], y = a[mid], z = a[hi];
        int32_t mn = x < y ? x : y, mx = x < y ? y : x;
        int32_t pivot = z < mn ? mn : (z > mx ? mx : z);
        int64_t i = lo, j = hi;
        while (i <= j) {
            while (a[i] < pivot) i++;
            while (a[j] > pivot) j--;
            if (i <= j) {
                int32_t t = a[i];
                a[i] = a[j];
                a[j] = t;
                i++;
                j--;
            }
        }
        if (j - lo < hi - i) {
            quicksort(a, lo, j);
            lo = i;
        } else {
            quicksort(a, i, hi);
            hi = j;
        }
    }
    insertion(a, lo, hi);
}

/* LSD radix, three 8-bit passes (MAXV < 2^24). Result ends up in b. */
static void radix(int32_t *a, int32_t *b) {
    int32_t *src = a, *dst = b;
    for (int shift = 0; shift < 24; shift += 8) {
        int64_t count[256] = {0};
        for (int64_t i = 0; i < N; i++) count[(src[i] >> shift) & 255]++;
        int64_t sum = 0;
        for (int k = 0; k < 256; k++) {
            int64_t c = count[k];
            count[k] = sum;
            sum += c;
        }
        for (int64_t i = 0; i < N; i++) {
            int32_t v = src[i];
            dst[count[(v >> shift) & 255]++] = v;
        }
        int32_t *t = src;
        src = dst;
        dst = t;
    }
}

static void counting(int32_t *a, int32_t *count) {
    for (int64_t i = 0; i < N; i++) count[a[i]]++;
    int64_t out = 0;
    for (int32_t v = 1; v <= MAXV; v++)
        for (int32_t c = count[v]; c > 0; c--) a[out++] = v;
}

static int cmp(const void *p, const void *q) {
    int32_t x = *(const int32_t *)p, y = *(const int32_t *)q;
    return (x > y) - (x < y);
}

int main(int argc, char **argv) {
    const char *mode = argc > 1 ? argv[1] : "radix";
    int64_t t0 = now_ns();
    int32_t *a = malloc(N * sizeof *a);
    if (!a) return 1;
    generate(a);
    int64_t t1 = now_ns();
    int32_t *out = a;
    if (!strcmp(mode, "quick")) {
        quicksort(a, 0, N - 1);
    } else if (!strcmp(mode, "radix")) {
        int32_t *b = calloc(N, sizeof *b);
        if (!b) return 1;
        radix(a, b);
        out = b;
    } else if (!strcmp(mode, "count")) {
        int32_t *c = calloc(MAXV + 1, sizeof *c);
        if (!c) return 1;
        counting(a, c);
    } else if (!strcmp(mode, "qsort")) {
        qsort(a, N, sizeof *a, cmp);
    } else {
        return 2;
    }
    int64_t t2 = now_ns();
    uint64_t h = 0;
    for (int64_t i = 0; i < N; i++) {
        if (i && out[i - 1] > out[i]) return 3;
        h = h * 31 + (uint64_t)out[i];
    }
    printf("first %d last %d hash %llu\n", out[0], out[N - 1], (unsigned long long)h);
    fprintf(stderr, "%lld %lld\n", (long long)(t1 - t0), (long long)(t2 - t1));
    return 0;
}
