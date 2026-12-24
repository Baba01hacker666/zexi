/* bench/std_math_float/std_math_float.c — the same benchmark with libm. */
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>

int main(int argc, char **argv) {
    int64_t scale = argc > 1 ? atoll(argv[1]) : 1;
    if (scale < 1) scale = 1;
    double a = 0.0, b = 0.0, c = 0.0;
    for (int64_t i = 0; i < 500000 * scale; i++) {
        double t = (double)(i % 10000) * 0.001 + 0.001;
        a += sqrt(t * 1000.0);
        double s = sin(t), co = cos(t);
        a += s * s + co * co;
        b += exp(t * 0.1) + log(t + 1.0);
        b += atan2(t, 2.0) + hypot(t, 3.0);
        c += pow(t + 1.0, 1.5) + floor(t * 7.3) + round(t * 3.7);
    }
    printf("std_math_float %lld %g %g %g\n", (long long)scale, a, b, c);
    return 0;
}
