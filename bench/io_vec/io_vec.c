// C baseline for io_vec.zx. Same generated inputs, values, output checksums,
// geometric vector growth (capacity starts at 4), and monotonic-ms timing.
#define _POSIX_C_SOURCE 200809L
#include <errno.h>
#include <inttypes.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>
#include <fcntl.h>

#define CHUNK 8192
#define MAX_BYTES (32u * 1024u * 1024u)
#define GROW(ptr, cap, want, T) do { \
    if ((want) > (cap)) { \
        size_t nc = (cap) ? (cap) : 4; \
        while (nc < (want)) { \
            if (nc > SIZE_MAX / 2) { nc = (want); break; } \
            nc *= 2; \
        } \
        if (nc > SIZE_MAX / sizeof(T)) exit(3); \
        void *np = realloc((ptr), nc * sizeof(T)); \
        if (!np) exit(3); \
        (ptr) = (T *)np; (cap) = nc; \
    } \
} while (0)

typedef struct { int64_t id; double score; } Sample;

static int64_t mono_ms(void) {
    struct timespec ts;
    if (clock_gettime(CLOCK_MONOTONIC, &ts) != 0) return 0;
    return (int64_t)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}

static int stream_file(const char *path) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) { perror("open"); return 1; }
    uint8_t buf[CHUNK];
    int64_t bytes = 0, sum = 0;
    int64_t start = mono_ms();
    for (;;) {
        ssize_t n = read(fd, buf, sizeof buf);
        if (n < 0 && errno == EINTR) continue;
        if (n < 0) { perror("read"); close(fd); return 1; }
        if (n == 0) break;
        for (ssize_t i = 0; i < n; i++) sum += buf[i];
        bytes += n;
    }
    int64_t elapsed = mono_ms() - start;
    if (close(fd) != 0) { perror("close"); return 1; }
    printf("IO %" PRId64 " %" PRId64 " %" PRId64 "\n", bytes, sum, elapsed);
    return 0;
}

static int read_all_probe(void) {
    uint8_t buf[4096];
    size_t total = 0;
    for (;;) {
        ssize_t n = read(STDIN_FILENO, buf, sizeof buf);
        if (n < 0 && errno == EINTR) continue;
        if (n < 0) { puts("READ_ALL ERROR"); return 1; }
        if (n == 0) { printf("READ_ALL OK %zu\n", total); return 0; }
        if ((size_t)n > MAX_BYTES - total) { puts("READ_ALL TOO_LARGE"); return 0; }
        total += (size_t)n;
    }
}

static int bench(size_t n) {
    uint8_t *u8 = NULL; size_t cu8 = 0;
    int64_t *i64 = NULL; size_t ci64 = 0;
    double *f64 = NULL; size_t cf64 = 0;
    bool *booleans = NULL; size_t cb = 0;
    char **strings = NULL; size_t cs = 0;
    Sample *samples = NULL; size_t cp = 0;
    int64_t start, push, walk, sum;
    size_t i;

    start = mono_ms();
    for (i = 0; i < n; i++) { GROW(u8, cu8, i + 1, uint8_t); u8[i] = (uint8_t)(i % 251); }
    push = mono_ms() - start; start = mono_ms(); sum = 0;
    for (i = 0; i < n; i++) sum += u8[i];
    walk = mono_ms() - start;
    printf("VEC u8 %zu %" PRId64 " %" PRId64 " %" PRId64 "\n", n, push, walk, sum);

    start = mono_ms();
    for (i = 0; i < n; i++) { GROW(i64, ci64, i + 1, int64_t); i64[i] = (int64_t)i; }
    push = mono_ms() - start; start = mono_ms(); sum = 0;
    for (i = 0; i < n; i++) sum += i64[i];
    walk = mono_ms() - start;
    printf("VEC i64 %zu %" PRId64 " %" PRId64 " %" PRId64 "\n", n, push, walk, sum);

    int64_t *reserved = n ? (int64_t *)malloc(n * sizeof *reserved) : NULL;
    if (n && !reserved) return 3;
    start = mono_ms();
    for (i = 0; i < n; i++) reserved[i] = (int64_t)i;
    push = mono_ms() - start; sum = 0;
    for (i = 0; i < n; i++) sum += reserved[i];
    printf("VEC i64_reserved %zu %" PRId64 " %" PRId64 "\n", n, push, sum);
    free(reserved);

    start = mono_ms();
    for (i = 0; i < n; i++) { GROW(f64, cf64, i + 1, double); f64[i] = (double)i * 0.5; }
    push = mono_ms() - start; start = mono_ms(); double fsum = 0.0;
    for (i = 0; i < n; i++) fsum += f64[i];
    walk = mono_ms() - start;
    printf("VEC f64 %zu %" PRId64 " %" PRId64 " %.1f\n", n, push, walk, fsum);

    start = mono_ms();
    for (i = 0; i < n; i++) { GROW(booleans, cb, i + 1, bool); booleans[i] = (i % 2) == 0; }
    push = mono_ms() - start; start = mono_ms(); sum = 0;
    for (i = 0; i < n; i++) if (booleans[i]) sum++;
    walk = mono_ms() - start;
    printf("VEC bool %zu %" PRId64 " %" PRId64 " %" PRId64 "\n", n, push, walk, sum);

    start = mono_ms();
    for (i = 0; i < n; i++) {
        GROW(strings, cs, i + 1, char *);
        strings[i] = strdup("record");
        if (!strings[i]) return 3;
    }
    push = mono_ms() - start; start = mono_ms(); sum = 0;
    for (i = 0; i < n; i++) sum += (int64_t)strlen(strings[i]);
    walk = mono_ms() - start;
    printf("VEC String %zu %" PRId64 " %" PRId64 " %" PRId64 "\n", n, push, walk, sum);

    start = mono_ms();
    for (i = 0; i < n; i++) {
        GROW(samples, cp, i + 1, Sample);
        samples[i] = (Sample){ (int64_t)i, (double)i * 0.25 };
    }
    push = mono_ms() - start; start = mono_ms(); sum = 0; double score = 0.0;
    for (i = 0; i < n; i++) { sum += samples[i].id; score += samples[i].score; }
    walk = mono_ms() - start;
    printf("VEC Sample %zu %" PRId64 " %" PRId64 " %" PRId64 " %.1f\n", n, push, walk, sum, score);

    for (i = 0; i < n; i++) free(strings[i]);
    free(u8); free(i64); free(f64); free(booleans); free(strings); free(samples);
    return 0;
}

int main(int argc, char **argv) {
    if (argc > 1 && strcmp(argv[1], "--io") == 0) {
        if (argc < 3) { fprintf(stderr, "usage: io_vec --io FILE\n"); return 2; }
        return stream_file(argv[2]);
    }
    if (argc > 1 && strcmp(argv[1], "--read-all") == 0) return read_all_probe();
    char *end = NULL;
    long long count = argc > 1 ? strtoll(argv[1], &end, 10) : 1000000;
    if (count < 1 || (argc > 1 && (!end || *end))) {
        fprintf(stderr, "usage: io_vec [ITEMS] | --io FILE | --read-all\n");
        return 2;
    }
    return bench((size_t)count);
}
