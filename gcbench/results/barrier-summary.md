# gcbench summary (10 runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 1121.7 ± 25.8 | 1232.8 ± 13.2 |
| mapcache | 997.7 ± 26.9 | 1053.5 ± 29.5 |
| jsonloop | 934.1 ± 14.3 | 1024.2 ± 9.9 |
| prodcons | 1197.9 ± 33.8 | 1324.3 ± 50.7 |

## Peak RSS (MiB)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 21.7 ± 0.1 | 21.9 ± 0.1 |
| mapcache | 51.6 ± 0.1 | 52.3 ± 0.1 |
| jsonloop | 16.2 ± 0.1 | 16.5 ± 0.1 |
| prodcons | 15.9 ± 0.1 | 16.1 ± 0.1 |

## Collections

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 80.0 ± 0.0 | 80.0 ± 0.0 |
| mapcache | 35.0 ± 0.0 | 35.0 ± 0.0 |
| jsonloop | 25.0 ± 0.0 | 25.0 ± 0.0 |
| prodcons | 108.0 ± 0.0 | 121.0 ± 0.0 |

## Max observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 17857.3 ± 3052.2 | 18327.9 ± 870.1 |
| mapcache | 5545.1 ± 279.6 | 6348.8 ± 358.8 |
| jsonloop | 1893.3 ± 421.0 | 2157.7 ± 178.5 |
| prodcons | 2004.9 ± 753.1 | 2985.1 ± 1315.5 |

## p99 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 15898.4 ± 720.5 | 17030.2 ± 388.1 |
| mapcache | 4886.2 ± 127.5 | 5637.8 ± 210.3 |
| jsonloop | 1394.9 ± 58.2 | 1671.1 ± 144.5 |
| prodcons | 1030.5 ± 36.2 | 1486.2 ± 68.0 |

## p99.9 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 17401.8 ± 2663.5 | 17845.1 ± 565.1 |
| mapcache | 5306.1 ± 151.3 | 6206.3 ± 260.3 |
| jsonloop | 1685.5 ± 40.9 | 2056.5 ± 98.5 |
| prodcons | 1319.8 ± 284.4 | 1865.7 ± 253.4 |
