/* bench/std_json/std_json.c — the same benchmark in plain C: a small
   recursive-descent parser building a tree, lookups by linear key search
   (borrowed, not copied), and a compact serializer. */
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct node node;
typedef struct { char *key; node *value; } field;
struct node {
    int kind; /* 0 null, 1 bool, 2 int, 3 num, 4 str, 5 arr, 6 obj */
    int b;
    long long i;
    double n;
    char *s;
    size_t slen;
    node **items;
    field *fields;
    size_t len, cap;
};

typedef struct { char *p; size_t n, cap; } buf;

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static void put(buf *b, const char *p, size_t n) {
    if (b->n + n + 1 > b->cap) {
        while (b->n + n + 1 > b->cap) b->cap = b->cap ? b->cap * 2 : 64;
        b->p = realloc(b->p, b->cap);
    }
    memcpy(b->p + b->n, p, n);
    b->n += n;
    b->p[b->n] = 0;
}

static node *new_node(int kind) {
    node *v = calloc(1, sizeof *v);
    v->kind = kind;
    return v;
}

static void free_node(node *v) {
    for (size_t i = 0; i < v->len; i++) {
        if (v->kind == 5) free_node(v->items[i]);
        else { free(v->fields[i].key); free_node(v->fields[i].value); }
    }
    free(v->items);
    free(v->fields);
    free(v->s);
    free(v);
}

static const char *ws(const char *p) {
    while (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r') p++;
    return p;
}

static void fail(void) { fputs("bad json\n", stderr); exit(1); }

static char *string(const char **pp, size_t *len) {
    const char *p = *pp + 1;
    buf o = { 0 };
    put(&o, "", 0);
    for (;;) {
        size_t k = strcspn(p, "\"\\");
        put(&o, p, k);
        p += k;
        if (*p == '"') break;
        if (*p != '\\') fail();
        p++;
        char c = *p++;
        if (c == 'n') c = '\n';
        else if (c == 't') c = '\t';
        else if (c == 'r') c = '\r';
        else if (c == 'b') c = '\b';
        else if (c == 'f') c = '\f';
        put(&o, &c, 1);
    }
    *pp = p + 1;
    *len = o.n;
    return o.p;
}

static node *value(const char **pp) {
    const char *p = ws(*pp);
    node *v;
    if (*p == '{') {
        v = new_node(6);
        p = ws(p + 1);
        while (*p != '}') {
            field f;
            size_t klen;
            if (*p != '"') fail();
            f.key = string(&p, &klen);
            p = ws(p);
            if (*p++ != ':') fail();
            f.value = value(&p);
            if (v->len == v->cap) {
                v->cap = v->cap ? v->cap * 2 : 4;
                v->fields = realloc(v->fields, v->cap * sizeof *v->fields);
            }
            v->fields[v->len++] = f;
            p = ws(p);
            if (*p == ',') p = ws(p + 1);
        }
        p++;
    } else if (*p == '[') {
        v = new_node(5);
        p = ws(p + 1);
        while (*p != ']') {
            node *item = value(&p);
            if (v->len == v->cap) {
                v->cap = v->cap ? v->cap * 2 : 4;
                v->items = realloc(v->items, v->cap * sizeof *v->items);
            }
            v->items[v->len++] = item;
            p = ws(p);
            if (*p == ',') p = ws(p + 1);
        }
        p++;
    } else if (*p == '"') {
        v = new_node(4);
        v->s = string(&p, &v->slen);
    } else if (strncmp(p, "true", 4) == 0) {
        v = new_node(1);
        v->b = 1;
        p += 4;
    } else if (strncmp(p, "false", 5) == 0) {
        v = new_node(1);
        p += 5;
    } else if (strncmp(p, "null", 4) == 0) {
        v = new_node(0);
        p += 4;
    } else {
        char *end;
        const char *q = p + (*p == '-');
        while (*q >= '0' && *q <= '9') q++;
        if (*q == '.' || *q == 'e' || *q == 'E') {
            v = new_node(3);
            v->n = strtod(p, &end);
        } else {
            v = new_node(2);
            v->i = strtoll(p, &end, 10);
        }
        if (end == p) fail();
        p = end;
    }
    *pp = p;
    return v;
}

static const node *get(const node *v, const char *key) {
    for (size_t i = 0; i < v->len; i++)
        if (strcmp(v->fields[i].key, key) == 0) return v->fields[i].value;
    return NULL;
}

static void quote(buf *o, const char *s, size_t n) {
    put(o, "\"", 1);
    size_t from = 0;
    for (size_t i = 0; i < n; i++) {
        unsigned char c = (unsigned char)s[i];
        if (c >= 32 && c != '"' && c != '\\') continue;
        put(o, s + from, i - from);
        from = i + 1;
        if (c == '"') put(o, "\\\"", 2);
        else if (c == '\\') put(o, "\\\\", 2);
        else if (c == '\n') put(o, "\\n", 2);
        else if (c == '\r') put(o, "\\r", 2);
        else if (c == '\t') put(o, "\\t", 2);
        else if (c == '\b') put(o, "\\b", 2);
        else if (c == '\f') put(o, "\\f", 2);
        else {
            char u[8];
            put(o, u, (size_t)snprintf(u, sizeof u, "\\u%04x", c));
        }
    }
    put(o, s + from, n - from);
    put(o, "\"", 1);
}

static void write_value(buf *o, const node *v) {
    char num[40];
    switch (v->kind) {
    case 0: put(o, "null", 4); break;
    case 1: if (v->b) put(o, "true", 4); else put(o, "false", 5); break;
    case 2: put(o, num, (size_t)snprintf(num, sizeof num, "%lld", v->i)); break;
    case 3: {
        int prec = 15, n;
        do n = snprintf(num, sizeof num, "%.*g", prec, v->n);
        while (strtod(num, NULL) != v->n && ++prec <= 17);
        put(o, num, (size_t)n);
        break;
    }
    case 4: quote(o, v->s, v->slen); break;
    case 5:
        put(o, "[", 1);
        for (size_t i = 0; i < v->len; i++) {
            if (i) put(o, ",", 1);
            write_value(o, v->items[i]);
        }
        put(o, "]", 1);
        break;
    default:
        put(o, "{", 1);
        for (size_t i = 0; i < v->len; i++) {
            if (i) put(o, ",", 1);
            quote(o, v->fields[i].key, strlen(v->fields[i].key));
            put(o, ":", 1);
            write_value(o, v->fields[i].value);
        }
        put(o, "}", 1);
    }
}

static buf build_doc(void) {
    buf d = { 0 };
    char tmp[256];
    put(&d, "{\"items\": [", 11);
    for (int i = 0; i < 2000; i++) {
        if (i) put(&d, ",\n", 2);
        put(&d, tmp, (size_t)snprintf(tmp, sizeof tmp,
            "{\"id\": %d, \"name\": \"item-%d\", \"note\": \"line\\none\\t\\\"two\\\"\", "
            "\"score\": %d.25, \"tags\": [\"alpha\", \"beta\", null], \"active\": true}",
            i, i, i));
    }
    put(&d, "], \"total\": 2000}", 17);
    return d;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    buf doc = build_doc();
    uint64_t h = 0;
    for (int64_t pass = 0; pass < 20 * scale; pass++) {
        const char *p = doc.p;
        node *v = value(&p);
        const node *items = get(v, "items");
        for (size_t i = 0; i < items->len; i++) {
            const node *it = items->items[i];
            h = mix(h, (uint64_t)get(it, "id")->i);
            h = mix(h, get(it, "name")->slen);
            h = mix(h, (uint64_t)(get(it, "score")->n * 4.0));
            h = mix(h, get(it, "tags")->len);
            if (get(it, "active")->b) h = mix(h, 1);
        }
        buf out = { 0 };
        write_value(&out, v);
        h = mix(h, out.n);
        for (size_t i = 0; i < out.n; i += 61) h = mix(h, (unsigned char)out.p[i]);
        free(out.p);
        free_node(v);
    }
    printf("std_json %lld %llu\n", (long long)scale, (unsigned long long)h);
    free(doc.p);
    return 0;
}
