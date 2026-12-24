/* bench/std_math_int/std_math_int.c — the same benchmark in plain C with the
   compiler's bit builtins and sqrt() for isqrt. */
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>

static int tz(uint64_t v) { return v ? __builtin_ctzll(v) : 64; }
static int lz(uint64_t v) { return v ? __builtin_clzll(v) : 64; }

static int64_t isqrt64(int64_t n) {
    if (n <= 0) return 0;
    int64_t r = (int64_t)sqrt((double)n);
    while (r * r > n) r--;
    while ((r + 1) * (r + 1) <= n) r++;
    return r;
}

static int64_t gcd(int64_t a, int64_t b) {
    while (b) {
        int64_t t = a % b;
        a = b;
        b = t;
    }
    return a;
}

static int64_t pow_mod(int64_t base, int64_t exp, int64_t m) {
    uint64_t r = 1, b = (uint64_t)(base % m);
    while (exp > 0) {
        if (exp & 1) r = r * b % (uint64_t)m;
        b = b * b % (uint64_t)m;
        exp >>= 1;
    }
    return (int64_t)r;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    uint64_t x = 12345;
    int64_t acc = 0;
    for (int64_t i = 0; i < 1000000 * scale; i++) {
        x = x * 6364136223846793005u + 1442695040888963407u;
        uint64_t y = x >> (i % 60);
        acc += __builtin_popcountll(x);
        acc += tz(y);
        acc += lz(y);
        acc += y ? 63 - lz(y) : 0;
        acc += isqrt64((int64_t)(x >> 24));
        acc += gcd((int64_t)(x >> 40), (int64_t)(x >> 48));
        if (i % 16 == 0) acc += pow_mod((int64_t)(x >> 32), 65537, 1000000007);
    }
    printf("std_math_int %lld %lld\n", (long long)scale, (long long)acc);
    return 0;
}
