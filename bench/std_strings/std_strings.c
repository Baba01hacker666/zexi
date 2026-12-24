/* bench/std_strings/std_strings.c — the same benchmark in plain C: every
   result is a fresh heap string, as the Zexi program owns its results. */
#include <ctype.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct { char *p; size_t n; } str;

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, str s) {
    uint64_t x = mix(h, s.n);
    for (size_t i = 0; i < s.n; i += 7) x = mix(x, (unsigned char)s.p[i]);
    return x;
}

static str str_new(const char *p, size_t n) {
    str s = { malloc(n + 1), n };
    memcpy(s.p, p, n);
    s.p[n] = 0;
    return s;
}

static str trim(const char *s) {
    while (isspace((unsigned char)*s)) s++;
    size_t n = strlen(s);
    while (n > 0 && isspace((unsigned char)s[n - 1])) n--;
    return str_new(s, n);
}

static str to_upper(const char *s) {
    str r = str_new(s, strlen(s));
    for (size_t i = 0; i < r.n; i++) r.p[i] = (char)toupper((unsigned char)r.p[i]);
    return r;
}

static str replace(const char *s, const char *from, const char *to) {
    size_t fl = strlen(from), tl = strlen(to), cap = strlen(s) + 16, n = 0;
    char *r = malloc(cap);
    const char *hit;
    while ((hit = strstr(s, from)) != NULL) {
        size_t k = (size_t)(hit - s);
        if (n + k + tl + 1 > cap) { cap = (n + k + tl + 1) * 2; r = realloc(r, cap); }
        memcpy(r + n, s, k); n += k;
        memcpy(r + n, to, tl); n += tl;
        s = hit + fl;
    }
    size_t k = strlen(s);
    if (n + k + 1 > cap) { cap = n + k + 1; r = realloc(r, cap); }
    memcpy(r + n, s, k); n += k;
    r[n] = 0;
    str out = { r, n };
    return out;
}

static size_t split(const char *s, const char *sep, str **out) {
    size_t cap = 16, n = 0, sl = strlen(sep);
    str *v = malloc(cap * sizeof *v);
    for (;;) {
        const char *p = strstr(s, sep);
        size_t len = p ? (size_t)(p - s) : strlen(s);
        if (n == cap) { cap *= 2; v = realloc(v, cap * sizeof *v); }
        v[n++] = str_new(s, len);
        if (!p) break;
        s = p + sl;
    }
    *out = v;
    return n;
}

static str join(const str *v, size_t n, const char *sep) {
    size_t sl = strlen(sep), total = 0;
    for (size_t i = 0; i < n; i++) total += v[i].n + (i ? sl : 0);
    char *r = malloc(total + 1);
    size_t at = 0;
    for (size_t i = 0; i < n; i++) {
        if (i) { memcpy(r + at, sep, sl); at += sl; }
        memcpy(r + at, v[i].p, v[i].n); at += v[i].n;
    }
    r[at] = 0;
    str out = { r, at };
    return out;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    char lines[64][96];
    for (int i = 0; i < 64; i++) {
        const char *tail = i % 3 == 0 ? " status=200 ok   "
                         : i % 3 == 1 ? " status=404 missing   " : " status=500 error   ";
        snprintf(lines[i], sizeof lines[i], "   2026-12-22 GET /api/v1/items/%d%s", i, tail);
    }
    char *lng = malloc(16 * 1000);
    size_t ln = 0;
    for (int i = 0; i < 1000; i++) ln += (size_t)sprintf(lng + ln, "%sfield-%d", i ? "," : "", i);
    uint64_t h = 0;
    for (int64_t pass = 0; pass < 1000 * scale; pass++) {
        for (int i = 0; i < 64; i++) {
            str t = trim(lines[i]);
            str u = to_upper(t.p);
            str r = replace(t.p, "status=", "code:");
            h = hash_str(h, u);
            h = hash_str(h, r);
            if (strstr(t.p, "error")) h = mix(h, 1);
            if (strncmp(t.p, "2026", 4) == 0) h = mix(h, 2);
            const char *at = strstr(t.p, "status");
            h = mix(h, (uint64_t)((at ? (int64_t)(at - t.p) : -1) + 2));
            free(t.p); free(u.p); free(r.p);
        }
        str *parts;
        size_t np = split(lng, ",", &parts);
        str joined = join(parts, np, ";");
        h = mix(h, np);
        h = hash_str(h, joined);
        for (size_t i = 0; i < np; i++) free(parts[i].p);
        free(parts);
        free(joined.p);
    }
    printf("std_strings %lld %llu\n", (long long)scale, (unsigned long long)h);
    free(lng);
    return 0;
}
