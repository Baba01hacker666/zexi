/* bench/std_html/std_html.c — the same benchmark in plain C. Values are
   kept as owned copies in a small array, searched linearly. */
#include <ctype.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct { char *p; size_t n, cap; } buf;
typedef struct { char *k, *v; } pair;

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, const buf *s) {
    uint64_t x = mix(h, s->n);
    for (size_t i = 0; i < s->n; i += 7) x = mix(x, (unsigned char)s->p[i]);
    return x;
}

static void put(buf *b, const char *p, size_t n) {
    if (b->n + n + 1 > b->cap) {
        while (b->n + n + 1 > b->cap) b->cap = b->cap ? b->cap * 2 : 64;
        b->p = realloc(b->p, b->cap);
    }
    memcpy(b->p + b->n, p, n);
    b->n += n;
    b->p[b->n] = 0;
}

static void escape_into(buf *o, const char *s, size_t n) {
    size_t from = 0;
    for (size_t i = 0; i < n; i++) {
        const char *r;
        switch (s[i]) {
            case '&': r = "&amp;"; break;
            case '<': r = "&lt;"; break;
            case '>': r = "&gt;"; break;
            case '"': r = "&quot;"; break;
            case '\'': r = "&#39;"; break;
            default: continue;
        }
        put(o, s + from, i - from);
        put(o, r, strlen(r));
        from = i + 1;
    }
    put(o, s + from, n - from);
}

static buf url_query(const char *s) {
    static const char *hex = "0123456789abcdef";
    buf o = { 0 };
    size_t n = strlen(s);
    o.cap = n * 3 + 1;
    o.p = malloc(o.cap);
    for (size_t i = 0; i < n; i++) {
        unsigned char c = (unsigned char)s[i];
        if (isalnum(c) || c == '-' || c == '.' || c == '_' || c == '~') {
            o.p[o.n++] = (char)c;
        } else {
            o.p[o.n++] = '%';
            o.p[o.n++] = hex[c >> 4];
            o.p[o.n++] = hex[c & 15];
        }
    }
    o.p[o.n] = 0;
    return o;
}

static void trim(const char **a, const char **b) {
    while (*a < *b && (unsigned char)**a <= ' ') (*a)++;
    while (*b > *a && (unsigned char)(*b)[-1] <= ' ') (*b)--;
}

static buf render(const char *tpl, const pair *v, int nv) {
    buf o = { 0 };
    size_t n = strlen(tpl), i = 0;
    while (i < n) {
        if (tpl[i] == '{' && i + 3 < n && tpl[i + 1] == '{' && tpl[i + 2] == '{' && tpl[i + 3] == '{') {
            put(&o, "{{", 2);
            i += 4;
            continue;
        }
        if (tpl[i] == '{' && i + 1 < n && tpl[i + 1] == '{') {
            const char *close = strstr(tpl + i + 2, "}}");
            if (close) {
                const char *a = tpl + i + 2, *b = close;
                trim(&a, &b);
                int raw = 0;
                const char *bar = memchr(a, '|', (size_t)(b - a));
                if (bar) {
                    const char *fa = bar + 1, *fb = b;
                    trim(&fa, &fb);
                    raw = fb - fa == 3 && memcmp(fa, "raw", 3) == 0;
                    b = bar;
                    trim(&a, &b);
                }
                for (int k = 0; k < nv; k++) {
                    if (strlen(v[k].k) == (size_t)(b - a) && memcmp(v[k].k, a, (size_t)(b - a)) == 0) {
                        if (raw) put(&o, v[k].v, strlen(v[k].v));
                        else escape_into(&o, v[k].v, strlen(v[k].v));
                        break;
                    }
                }
                i = (size_t)(close - tpl) + 2;
                continue;
            }
        }
        put(&o, tpl + i, 1);
        i++;
    }
    return o;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    const char *body = "Tom & Jerry's <b>\"great\"</b> adventure through a long, plain sentence of text that needs no escaping at all, followed by more of it.";
    const char *query = "name=zexi lang&tags=a,b,c&q=100% sure? yes/no #1";
    const char *tpl = "<tr><td>{{id}}</td><td>{{ name }}</td><td>{{note}}</td><td>{{ raw | raw }}</td></tr>\n";
    uint64_t h = 0;
    for (int64_t pass = 0; pass < 500 * scale; pass++) {
        for (int i = 0; i < 100; i++) {
            buf e = { 0 };
            escape_into(&e, body, strlen(body));
            h = hash_str(h, &e);
            buf q = url_query(query);
            h = hash_str(h, &q);
            char id[24];
            snprintf(id, sizeof id, "%d", i);
            pair v[4] = { { strdup("id"), strdup(id) }, { strdup("name"), strdup("<zexi>") },
                          { strdup("note"), strdup("fast & small") }, { strdup("raw"), strdup("<i>ok</i>") } };
            buf row = render(tpl, v, 4);
            h = hash_str(h, &row);
            for (int k = 0; k < 4; k++) { free(v[k].k); free(v[k].v); }
            free(e.p); free(q.p); free(row.p);
        }
    }
    printf("std_html %lld %llu\n", (long long)scale, (unsigned long long)h);
    return 0;
}
