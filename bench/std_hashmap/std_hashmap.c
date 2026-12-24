/* bench/std_hashmap/std_hashmap.c — the same benchmark in plain C: an
   open-addressing table with linear probing and FNV-1a, owning its keys. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct { char *key; int64_t value; uint64_t hash; } slot;
typedef struct { slot *s; size_t cap, len; } map;

static uint64_t fnv(const char *p) {
    uint64_t h = 14695981039346656037u;
    for (; *p; p++) h = (h ^ (unsigned char)*p) * 1099511628211u;
    return h;
}

static slot *find(const map *m, const char *k, uint64_t h) {
    size_t i = h & (m->cap - 1);
    while (m->s[i].key && !(m->s[i].hash == h && strcmp(m->s[i].key, k) == 0))
        i = (i + 1) & (m->cap - 1);
    return &m->s[i];
}

static void grow(map *m) {
    map n = { calloc(m->cap ? m->cap * 2 : 8, sizeof(slot)), m->cap ? m->cap * 2 : 8, m->len };
    for (size_t i = 0; i < m->cap; i++)
        if (m->s[i].key) *find(&n, m->s[i].key, m->s[i].hash) = m->s[i];
    free(m->s);
    *m = n;
}

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    static char *words[20000];
    for (int i = 0; i < 20000; i++) {
        char buf[32];
        snprintf(buf, sizeof buf, "word-%d", i * 7919);
        words[i] = strdup(buf);
    }
    map m = { 0 };
    uint64_t x = 12345;
    for (int64_t n = 0; n < 2000000 * scale; n++) {
        x = x * 6364136223846793005u + 1442695040888963407u;
        const char *w = words[(x >> 33) % 20000];
        uint64_t h = fnv(w);
        if (m.len * 10 >= m.cap * 7) grow(&m);
        slot *s = find(&m, w, h);
        if (!s->key) {
            s->key = strdup(w);
            s->hash = h;
            m.len++;
        }
        s->value++;
    }
    int64_t sum = (int64_t)m.len;
    for (int i = 0; i < 20000; i++) {
        slot *s = find(&m, words[i], fnv(words[i]));
        sum = (int64_t)((uint64_t)sum * 31 + (uint64_t)(s->key ? s->value : 7));
    }
    printf("std_hashmap %lld %lld\n", (long long)scale, (long long)sum);
    return 0;
}
