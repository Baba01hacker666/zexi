/* bench/std_path_url/std_path_url.c — the same benchmark in plain C; every
   result is a fresh heap string. */
#include <ctype.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static uint64_t mix(uint64_t h, uint64_t v) { return h * 1000003u + v; }

static uint64_t hash_str(uint64_t h, const char *s) {
    size_t n = strlen(s);
    uint64_t x = mix(h, n);
    for (size_t i = 0; i < n; i += 3) x = mix(x, (unsigned char)s[i]);
    return x;
}

static char *dup_n(const char *s, size_t n) {
    char *r = malloc(n + 1);
    memcpy(r, s, n);
    r[n] = 0;
    return r;
}

static char *join(const char *a, const char *b) {
    if (b[0] == '/') return strdup(b);
    size_t la = strlen(a), lb = strlen(b);
    int slash = la > 0 && a[la - 1] == '/';
    char *r = malloc(la + lb + 2);
    memcpy(r, a, la);
    if (!slash) r[la++] = '/';
    memcpy(r + la, b, lb + 1);
    return r;
}

static char *clean(const char *p) {
    int absolute = p[0] == '/';
    char *o = malloc(strlen(p) + 2);
    size_t base = 0, used = 0;
    if (absolute) o[base++] = '/';
    while (*p) {
        while (*p == '/') p++;
        const char *start = p;
        while (*p && *p != '/') p++;
        size_t len = (size_t)(p - start);
        if (len == 0 || (len == 1 && start[0] == '.')) continue;
        if (len == 2 && start[0] == '.' && start[1] == '.') {
            while (used > 0 && o[base + used - 1] != '/') used--;
            if (used > 0) used--;
            continue;
        }
        if (used > 0) o[base + used++] = '/';
        memcpy(o + base + used, start, len);
        used += len;
    }
    if (base + used == 0) {
        o[0] = '.';
        used = 1;
    }
    o[base + used] = 0;
    return o;
}

static char *base_name(const char *p) {
    size_t n = strlen(p);
    while (n > 1 && p[n - 1] == '/') n--;
    const char *slash = strrchr(p, '/');
    if (!slash || slash == p + n - 1) return dup_n(p, n);
    return strdup(slash + 1);
}

static char *dir_name(const char *p) {
    const char *slash = strrchr(p, '/');
    if (!slash) return strdup(".");
    if (slash == p) return strdup("/");
    return dup_n(p, (size_t)(slash - p));
}

static char *ext(const char *p) {
    const char *slash = strrchr(p, '/');
    const char *start = slash ? slash + 1 : p;
    const char *dot = strrchr(start, '.');
    return dot && dot != start ? strdup(dot) : strdup("");
}

typedef struct {
    char *scheme, *host, *path, *query, *fragment;
    long port;
} url;

static url parse(const char *s) {
    url u = { 0 };
    u.port = -1;
    const char *cur = s, *colon = strstr(s, "://");
    if (colon) {
        u.scheme = dup_n(cur, (size_t)(colon - cur));
        cur = colon + 3;
    } else {
        u.scheme = strdup("");
    }
    const char *end = cur + strlen(cur), *frag = strchr(cur, '#');
    u.fragment = strdup(frag ? frag + 1 : "");
    if (frag) end = frag;
    const char *q = strchr(cur, '?');
    const char *authority_end = q ? q : end;
    if (q) {
        const char *qend = frag && frag > q ? frag : end;
        u.query = dup_n(q + 1, (size_t)(qend - (q + 1)));
    } else {
        u.query = strdup("");
    }
    const char *slash = strchr(cur, '/');
    if (slash && slash < authority_end) {
        u.host = dup_n(cur, (size_t)(slash - cur));
        u.path = dup_n(slash, (size_t)(authority_end - slash));
    } else {
        u.host = dup_n(cur, (size_t)(authority_end - cur));
        u.path = strdup("");
    }
    char *pc = strrchr(u.host, ':');
    if (pc && pc[1]) {
        char *check;
        long v = strtol(pc + 1, &check, 10);
        if (*check == 0 && v >= 0 && v <= 65535) {
            u.port = v;
            *pc = 0;
        }
    }
    return u;
}

static int hexv(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

static char *decode_n(const char *s, size_t len) {
    char *d = malloc(len + 1);
    size_t n = 0;
    for (size_t i = 0; i < len; i++) {
        if (s[i] == '%' && i + 2 < len) {
            int a = hexv(s[i + 1]), b = hexv(s[i + 2]);
            if (a >= 0 && b >= 0) {
                d[n++] = (char)(a * 16 + b);
                i += 2;
                continue;
            }
        }
        d[n++] = s[i] == '+' ? ' ' : s[i];
    }
    d[n] = 0;
    return d;
}

static char *encode(const char *s) {
    static const char *hex = "0123456789ABCDEF";
    char *d = malloc(3 * strlen(s) + 1);
    size_t n = 0;
    for (; *s; s++) {
        unsigned char c = (unsigned char)*s;
        if (isalnum(c) || c == '-' || c == '_' || c == '.' || c == '~') d[n++] = (char)c;
        else {
            d[n++] = '%';
            d[n++] = hex[c >> 4];
            d[n++] = hex[c & 15];
        }
    }
    d[n] = 0;
    return d;
}

static char *query_get(const char *query, const char *key) {
    size_t kl = strlen(key);
    while (*query) {
        const char *amp = strchr(query, '&');
        size_t len = amp ? (size_t)(amp - query) : strlen(query);
        const char *eq = memchr(query, '=', len);
        if (eq && (size_t)(eq - query) == kl && memcmp(query, key, kl) == 0)
            return decode_n(eq + 1, len - (size_t)(eq - query) - 1);
        if (!amp) break;
        query = amp + 1;
    }
    return strdup("");
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    const char *target = "http://user.example.com:8080/api/v2/search?q=hello+zexi%21&page=3&sort=desc#results";
    uint64_t h = 0;
    for (int64_t i = 0; i < 20000 * scale; i++) {
        char *joined = join("/srv/www", "static/../img/./logo.tar.gz");
        h = hash_str(h, joined);
        char *c = clean(joined);
        h = hash_str(h, c);
        char *b = base_name(c);
        h = hash_str(h, b);
        char *d = dir_name(c);
        h = hash_str(h, d);
        char *e = ext(c);
        h = hash_str(h, e);
        url u = parse(target);
        h = hash_str(h, u.scheme);
        h = hash_str(h, u.host);
        h = mix(h, (uint64_t)u.port);
        h = hash_str(h, u.path);
        h = hash_str(h, u.query);
        h = hash_str(h, u.fragment);
        char *q = query_get(u.query, "q");
        h = hash_str(h, q);
        char *en = encode(q);
        h = hash_str(h, en);
        char *de = decode_n(en, strlen(en));
        h = hash_str(h, de);
        free(joined); free(c); free(b); free(d); free(e);
        free(u.scheme); free(u.host); free(u.path); free(u.query); free(u.fragment);
        free(q); free(en); free(de);
    }
    printf("std_path_url %lld %llu\n", (long long)scale, (unsigned long long)h);
    return 0;
}
