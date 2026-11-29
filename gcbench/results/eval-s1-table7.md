# Table 7 metrics, -gc=lxr with -tags=gcphases (5 alternating runs, means)

| benchmark | stage | ms | collections | full | pauses_per_s | p50_ms | p95_ms | max_ms | slowpaths_per_ms | young_pct | old_pct | trace_pct | stuck_pct |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| bintrees | lxr-prev | 809.90 | 82.00 | 3.00 | 100.04 | 0.13 | 12.93 | 24.41 | 1.75 | 94.63 | 5.37 | 0.00 | 0.00 |
| bintrees | lxr-s1 | 725.30 | 82.00 | 3.00 | 111.70 | 0.12 | 13.67 | 24.31 | 1.96 | 94.63 | 5.37 | 0.00 | 0.00 |
| mapcache | lxr-prev | 1407.44 | 37.00 | 4.00 | 25.58 | 7.85 | 10.41 | 18.26 | 1504.54 | 28.46 | 71.54 | 0.00 | 0.00 |
| mapcache | lxr-s1 | 1391.40 | 37.00 | 4.00 | 25.89 | 7.80 | 9.55 | 18.27 | 1523.10 | 28.48 | 71.52 | 0.00 | 0.00 |
| jsonloop | lxr-prev | 1087.14 | 27.00 | 3.00 | 23.92 | 0.12 | 0.14 | 4.63 | 0.59 | 99.78 | 0.22 | 0.00 | 0.00 |
| jsonloop | lxr-s1 | 1102.42 | 27.00 | 3.00 | 23.58 | 0.11 | 0.14 | 5.00 | 0.75 | 99.78 | 0.22 | 0.00 | 0.00 |
| prodcons | lxr-prev | 1491.72 | 123.00 | 3.00 | 81.87 | 1.16 | 1.81 | 4.72 | 330.27 | 87.77 | 12.23 | 0.00 | 0.00 |
| prodcons | lxr-s1 | 1473.44 | 123.00 | 3.00 | 82.86 | 1.13 | 1.73 | 4.35 | 334.25 | 87.79 | 12.21 | 0.00 | 0.00 |

Share of per-collection block visits in count-only collections, new stage (%):

| benchmark | young | dirty only | stays stale | left alone |
|---|---|---|---|---|
| bintrees | 74.7 | 2.3 | 0.0 | 23.0 |
| mapcache | 99.7 | 0.3 | 0.0 | 0.0 |
| jsonloop | 100.0 | 0.0 | 0.0 | 0.0 |
| prodcons | 93.8 | 6.2 | 0.0 | 0.0 |
