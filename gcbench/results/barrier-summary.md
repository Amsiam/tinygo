# gcbench summary (10 runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 1149.2 ± 19.5 | 1359.3 ± 28.0 |
| mapcache | 1036.3 ± 26.6 | 1180.6 ± 28.5 |
| jsonloop | 1188.3 ± 211.9 | 1119.3 ± 57.5 |
| prodcons | 1487.5 ± 121.0 | 1618.3 ± 30.2 |

## Peak RSS (MiB)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 21.7 ± 0.1 | 21.9 ± 0.1 |
| mapcache | 51.6 ± 0.1 | 56.3 ± 0.1 |
| jsonloop | 16.2 ± 0.1 | 16.4 ± 0.1 |
| prodcons | 15.9 ± 0.1 | 16.2 ± 0.1 |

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
| bintrees | 17287.2 ± 344.9 | 19573.2 ± 841.2 |
| mapcache | 5898.3 ± 396.7 | 5900.4 ± 299.3 |
| jsonloop | 4152.6 ± 2949.7 | 2578.6 ± 831.3 |
| prodcons | 4989.4 ± 1611.3 | 3681.3 ± 945.8 |

## p99 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 16235.7 ± 585.5 | 17820.8 ± 426.5 |
| mapcache | 5226.3 ± 182.7 | 5204.4 ± 142.7 |
| jsonloop | 1837.8 ± 504.9 | 1732.2 ± 124.9 |
| prodcons | 1971.6 ± 824.6 | 1887.7 ± 58.6 |

## p99.9 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 16755.5 ± 511.7 | 18866.7 ± 436.0 |
| mapcache | 5732.3 ± 391.4 | 5641.4 ± 162.1 |
| jsonloop | 2775.6 ± 1001.2 | 2166.3 ± 110.5 |
| prodcons | 3396.8 ± 1354.4 | 2745.8 ± 689.2 |
