/* bench/std_csv/std_csv.c — the same benchmark in plain C. */
#include <ctype.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct { char *p; size_t n, cap; } buf;

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, const buf *s) {
    uint64_t x = mix(h, s->n);
    for (size_t i = 0; i < s->n; i += 7) x = mix(x, (unsigned char)s->p[i]);
    return x;
}

static void put(buf *b, const char *p, size_t n) {
    if (b->n + n + 1 > b->cap) {
        while (b->n + n + 1 > b->cap) b->cap = b->cap ? b->cap * 2 : 32;
        b->p = realloc(b->p, b->cap);
    }
    memcpy(b->p + b->n, p, n);
    b->n += n;
    b->p[b->n] = 0;
}

/* Parse the record into freshly allocated fields. */
static size_t parse(const char *cur, buf **out) {
    size_t n = 0, cap = 8;
    buf *f = malloc(cap * sizeof *f);
    int more = *cur != 0;
    while (more) {
        buf v = { 0 };
        put(&v, "", 0);
        if (*cur == '"') {
            cur++;
            while (*cur) {
                if (*cur == '"' && cur[1] == '"') { put(&v, "\"", 1); cur += 2; }
                else if (*cur == '"') { cur++; break; }
                else {
                    size_t k = strcspn(cur, "\"");
                    put(&v, cur, k);
                    cur += k;
                }
            }
        } else {
            size_t k = strcspn(cur, ",");
            put(&v, cur, k);
            cur += k;
        }
        if (*cur == ',') cur++; /* a comma means another field follows */
        else more = *cur != 0;
        if (n == cap) { cap *= 2; f = realloc(f, cap * sizeof *f); }
        f[n++] = v;
    }
    *out = f;
    return n;
}

static buf write_record(const buf *f, size_t n) {
    buf o = { 0 };
    put(&o, "", 0);
    for (size_t i = 0; i < n; i++) {
        if (i) put(&o, ",", 1);
        const char *s = f[i].p;
        size_t len = f[i].n;
        int quote = strpbrk(s, ",\"\r\n") != NULL ||
                    (len && (isspace((unsigned char)s[0]) || isspace((unsigned char)s[len - 1])));
        if (!quote) { put(&o, s, len); continue; }
        put(&o, "\"", 1);
        for (;;) {
            const char *q = strchr(s, '"');
            if (!q) break;
            put(&o, s, (size_t)(q - s) + 1);
            put(&o, "\"", 1);
            s = q + 1;
        }
        put(&o, s, strlen(s));
        put(&o, "\"", 1);
    }
    return o;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    static char lines[100][160];
    for (int i = 0; i < 100; i++)
        snprintf(lines[i], sizeof lines[i],
                 "%d,widget,\"a, quoted \"\"name\"\"\",12.50,in stock,%d,\"multi word description of the item\",blue,",
                 i, i * 17);
    uint64_t h = 0;
    for (int64_t pass = 0; pass < 1000 * scale; pass++) {
        for (int i = 0; i < 100; i++) {
            buf *f;
            size_t n = parse(lines[i], &f);
            h = mix(h, n);
            h = hash_str(h, &f[2]);
            buf out = write_record(f, n);
            h = hash_str(h, &out);
            for (size_t k = 0; k < n; k++) free(f[k].p);
            free(f);
            free(out.p);
        }
    }
    printf("std_csv %lld %llu\n", (long long)scale, (unsigned long long)h);
    return 0;
}
