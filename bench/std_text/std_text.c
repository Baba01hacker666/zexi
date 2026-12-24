/* bench/std_text/std_text.c — the same benchmark in plain C with libc's
   strstr/memchr. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct { char *p; size_t n, cap; } buf;

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, const char *s, size_t n) {
    uint64_t x = mix(h, n);
    for (size_t i = 0; i < n; i += 61) x = mix(x, (unsigned char)s[i]);
    return x;
}

static void buf_put(buf *b, const char *p, size_t n) {
    if (b->n + n + 1 > b->cap) {
        while (b->n + n + 1 > b->cap) b->cap = b->cap ? b->cap * 2 : 64;
        b->p = realloc(b->p, b->cap);
    }
    memcpy(b->p + b->n, p, n);
    b->n += n;
    b->p[b->n] = 0;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    static const char *words[] = { "the", "quick", "brown", "fox", "jumps",
                                   "over", "lazy", "dog", "and" };
    buf corpus = { 0 };
    uint64_t x = 12345;
    for (int i = 0; i < 200000; i++) {
        x = x * 6364136223846793005u + 1442695040888963407u;
        uint64_t k = x >> 60;
        const char *w = words[k < 8 ? k : 8];
        buf_put(&corpus, w, strlen(w));
        buf_put(&corpus, i % 11 == 10 ? "\n" : " ", 1);
    }
    const char *s = corpus.p;
    size_t n = corpus.n;
    uint64_t h = 0;
    for (int64_t pass = 0; pass < 30 * scale; pass++) {
        int64_t count = 0;
        for (const char *p = s; (p = strstr(p, "fox")) != NULL; p += 3) count++;
        h = mix(h, (uint64_t)count);

        buf r = { 0 };
        const char *cur = s, *hit;
        while ((hit = strstr(cur, "dog")) != NULL) {
            buf_put(&r, cur, (size_t)(hit - cur));
            buf_put(&r, "wolf", 4);
            cur = hit + 3;
        }
        buf_put(&r, cur, strlen(cur));
        h = hash_str(h, r.p, r.n);
        free(r.p);

        char *u = malloc(n + 1);
        for (size_t i = 0; i < n; i++) {
            unsigned char c = (unsigned char)s[i];
            u[i] = (char)(c >= 'a' && c <= 'z' ? c - 32 : c);
        }
        u[n] = 0;
        h = hash_str(h, u, n);
        free(u);

        const char *z = strstr(s, "zebra!");
        h = mix(h, (uint64_t)((z ? (int64_t)(z - s) : -1) + 2));

        uint64_t nw = 0;
        int in_word = 0;
        for (size_t i = 0; i < n; i++) {
            char c = s[i];
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f') in_word = 0;
            else if (!in_word) { nw++; in_word = 1; }
        }
        h = mix(h, nw);

        uint64_t nl = 0;
        for (const char *p = s; (p = memchr(p, '\n', (size_t)(s + n - p))) != NULL; p++) nl++;
        h = mix(h, nl);

        size_t cap = 16, nls = 0;
        char **ls = malloc(cap * sizeof *ls);
        size_t *lens = malloc(cap * sizeof *lens);
        const char *p = s;
        for (;;) {
            const char *e = memchr(p, '\n', (size_t)(s + n - p));
            size_t len = e ? (size_t)(e - p) : (size_t)(s + n - p);
            if (nls == cap) {
                cap *= 2;
                ls = realloc(ls, cap * sizeof *ls);
                lens = realloc(lens, cap * sizeof *lens);
            }
            ls[nls] = malloc(len + 1);
            memcpy(ls[nls], p, len);
            ls[nls][len] = 0;
            lens[nls++] = len;
            if (!e) break;
            p = e + 1;
        }
        h = mix(h, nls);
        h = hash_str(h, ls[nls / 2], lens[nls / 2]);
        for (size_t i = 0; i < nls; i++) free(ls[i]);
        free(ls);
        free(lens);
    }
    printf("std_text %lld %llu\n", (long long)scale, (unsigned long long)h);
    free(corpus.p);
    return 0;
}
