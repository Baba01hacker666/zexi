/* bench/std_conv/std_conv.c — the same benchmark with snprintf/strtoll, each
   result a fresh heap string. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, const char *s) {
    size_t n = strlen(s);
    uint64_t x = mix(h, n);
    for (size_t i = 0; i < n; i++) x = mix(x, (unsigned char)s[i]);
    return x;
}

static char *thousands(int64_t n) {
    char digits[24];
    uint64_t m = n < 0 ? 0 - (uint64_t)n : (uint64_t)n;
    int len = snprintf(digits, sizeof digits, "%llu", (unsigned long long)m);
    char *o = malloc((size_t)len + len / 3 + 2);
    int k = 0;
    if (n < 0) o[k++] = '-';
    for (int i = 0; i < len; i++) {
        if (i && (len - i) % 3 == 0) o[k++] = ',';
        o[k++] = digits[i];
    }
    o[k] = 0;
    return o;
}

static char *hex_lower(int64_t n) {
    char tmp[24];
    uint64_t m = n < 0 ? 0 - (uint64_t)n : (uint64_t)n;
    snprintf(tmp, sizeof tmp, "%s%llx", n < 0 ? "-" : "", (unsigned long long)m);
    return strdup(tmp);
}

static char *pad_left(const char *s, size_t width, char fill) {
    size_t n = strlen(s), pad = n < width ? width - n : 0;
    char *o = malloc(pad + n + 1);
    memset(o, fill, pad);
    memcpy(o + pad, s, n + 1);
    return o;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    uint64_t h = 0, x = 12345;
    for (int64_t i = 0; i < 200000 * scale; i++) {
        x = x * 6364136223846793005u + 1442695040888963407u;
        int64_t n = (int64_t)(x >> 20) - 8000000000000;
        char tmp[64];
        snprintf(tmp, sizeof tmp, "%lld", (long long)n);
        char *d = strdup(tmp);
        h = hash_str(h, d);
        char *end;
        long long v = strtoll(d, &end, 10);
        h = mix(h, *end ? 1 : (uint64_t)v);
        char *t = thousands(n);
        h = hash_str(h, t);
        char *hx = hex_lower(n);
        h = hash_str(h, hx);
        snprintf(tmp, sizeof tmp, "%.3f", (double)(x >> 40) / 128.0);
        char *f = strdup(tmp);
        h = hash_str(h, f);
        double dv = strtod(f, &end);
        h = mix(h, *end ? 1 : (uint64_t)(dv * 1000.0));
        char *p = pad_left(d, 24, '*');
        h = hash_str(h, p);
        free(d); free(t); free(hx); free(f); free(p);
    }
    printf("std_conv %lld %llu\n", (long long)scale, (unsigned long long)h);
    return 0;
}
