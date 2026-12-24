/* bench/std_codec/std_codec.c — the same benchmark in plain C: table-driven
   hex and base64 decoding and CRC-32, zlib-style block modulo for Adler-32. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, const unsigned char *s, size_t n) {
    uint64_t x = mix(h, n);
    for (size_t i = 0; i < n; i += 61) x = mix(x, s[i]);
    return x;
}

static const char b64chars[] =
    "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

static unsigned char *b64_encode(const unsigned char *d, size_t n, size_t *out_n) {
    unsigned char *o = malloc((n + 2) / 3 * 4 + 1);
    size_t i = 0, k = 0;
    for (; i + 3 <= n; i += 3) {
        uint32_t v = (uint32_t)d[i] << 16 | (uint32_t)d[i + 1] << 8 | d[i + 2];
        o[k++] = b64chars[v >> 18];
        o[k++] = b64chars[(v >> 12) & 63];
        o[k++] = b64chars[(v >> 6) & 63];
        o[k++] = b64chars[v & 63];
    }
    if (n - i == 1) {
        o[k++] = b64chars[d[i] >> 2];
        o[k++] = b64chars[(d[i] & 3) << 4];
        o[k++] = '=';
        o[k++] = '=';
    } else if (n - i == 2) {
        o[k++] = b64chars[d[i] >> 2];
        o[k++] = b64chars[((d[i] & 3) << 4) | (d[i + 1] >> 4)];
        o[k++] = b64chars[(d[i + 1] & 15) << 2];
        o[k++] = '=';
    }
    o[k] = 0;
    *out_n = k;
    return o;
}

static unsigned char *b64_decode(const unsigned char *s, size_t n, size_t *out_n) {
    static signed char t[256];
    if (!t['B']) {
        memset(t, -1, sizeof t);
        for (int i = 0; i < 64; i++) t[(unsigned char)b64chars[i]] = (signed char)i;
        t['-'] = 62;
        t['_'] = 63;
    }
    unsigned char *o = malloc(n / 4 * 3 + 3);
    size_t k = 0;
    uint32_t acc = 0;
    int m = 0;
    for (size_t i = 0; i < n; i++) {
        unsigned char c = s[i];
        if (c == '=' || c == ' ' || c == '\t' || c == '\n' || c == '\r') continue;
        if (t[c] < 0) exit(1);
        acc = acc << 6 | (uint32_t)t[c];
        if (++m == 4) {
            o[k++] = (unsigned char)(acc >> 16);
            o[k++] = (unsigned char)(acc >> 8);
            o[k++] = (unsigned char)acc;
            m = 0;
            acc = 0;
        }
    }
    if (m == 2) o[k++] = (unsigned char)(acc >> 4);
    else if (m == 3) {
        o[k++] = (unsigned char)(acc >> 10);
        o[k++] = (unsigned char)(acc >> 2);
    }
    *out_n = k;
    return o;
}

static unsigned char *hex_encode(const unsigned char *d, size_t n, size_t *out_n) {
    static const char *digits = "0123456789abcdef";
    unsigned char *o = malloc(2 * n + 1);
    for (size_t i = 0; i < n; i++) {
        o[2 * i] = digits[d[i] >> 4];
        o[2 * i + 1] = digits[d[i] & 15];
    }
    o[2 * n] = 0;
    *out_n = 2 * n;
    return o;
}

static unsigned char *hex_decode(const unsigned char *s, size_t n, size_t *out_n) {
    static signed char t[256];
    if (!t['B']) {
        memset(t, -1, sizeof t);
        for (int i = 0; i < 16; i++) {
            t[(unsigned char)"0123456789abcdef"[i]] = (signed char)i;
            t[(unsigned char)"0123456789ABCDEF"[i]] = (signed char)i;
        }
    }
    unsigned char *o = malloc(n / 2 + 1);
    size_t k = 0;
    int hi = -1;
    for (size_t i = 0; i < n; i++) {
        int c = s[i];
        int v = t[c];
        if (v < 0) {
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r') continue;
            exit(1);
        }
        if (hi < 0) hi = v;
        else { o[k++] = (unsigned char)(hi << 4 | v); hi = -1; }
    }
    *out_n = k;
    return o;
}

static uint32_t crc32_of(const unsigned char *d, size_t n) {
    static uint32_t t[256];
    if (!t[1]) {
        for (uint32_t i = 0; i < 256; i++) {
            uint32_t c = i;
            for (int k = 0; k < 8; k++) c = c & 1 ? 0xEDB88320u ^ (c >> 1) : c >> 1;
            t[i] = c;
        }
    }
    uint32_t c = 0xFFFFFFFFu;
    for (size_t i = 0; i < n; i++) c = t[(c ^ d[i]) & 0xFF] ^ (c >> 8);
    return c ^ 0xFFFFFFFFu;
}

static uint32_t adler32_of(const unsigned char *d, size_t n) {
    uint32_t a = 1, b = 0;
    size_t i = 0;
    while (i < n) {
        size_t end = n - i > 5552 ? i + 5552 : n;
        for (; i < end; i++) {
            a += d[i];
            b += a;
        }
        a %= 65521;
        b %= 65521;
    }
    return b * 65536 + a;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    size_t n = 262144;
    unsigned char *data = malloc(n);
    uint64_t x = 12345;
    for (size_t i = 0; i < n; i++) {
        x = x * 6364136223846793005u + 1442695040888963407u;
        data[i] = (unsigned char)(x >> 56);
    }
    uint64_t h = 0;
    for (int64_t pass = 0; pass < 8 * scale; pass++) {
        size_t bn, dn, hn, un;
        unsigned char *b = b64_encode(data, n, &bn);
        h = hash_str(h, b, bn);
        unsigned char *d = b64_decode(b, bn, &dn);
        h = hash_str(h, d, dn);
        unsigned char *hx = hex_encode(data, n, &hn);
        h = hash_str(h, hx, hn);
        unsigned char *u = hex_decode(hx, hn, &un);
        h = hash_str(h, u, un);
        h = mix(h, crc32_of(data, n));
        h = mix(h, adler32_of(data, n));
        uint32_t f32 = 0x811C9DC5u;
        for (size_t i = 0; i < n; i++) f32 = (f32 ^ data[i]) * 0x01000193u;
        h = mix(h, f32);
        uint64_t f64 = 0xCBF29CE484222325u;
        for (size_t i = 0; i < n; i++) f64 = (f64 ^ data[i]) * 0x100000001B3u;
        h = mix(h, f64);
        free(b); free(d); free(hx); free(u);
    }
    printf("std_codec %lld %llu\n", (long long)scale, (unsigned long long)h);
    free(data);
    return 0;
}
