# gcbench summary (10 runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 1132.8 ± 25.0 | 1265.8 ± 18.5 |
| mapcache | 1024.5 ± 29.9 | 1058.1 ± 33.1 |
| jsonloop | 941.0 ± 7.9 | 1036.2 ± 6.4 |
| prodcons | 1325.2 ± 31.0 | 1440.4 ± 23.6 |

## Peak RSS (MiB)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 21.7 ± 0.1 | 21.9 ± 0.1 |
| mapcache | 51.7 ± 0.2 | 52.4 ± 0.1 |
| jsonloop | 16.2 ± 0.1 | 16.5 ± 0.1 |
| prodcons | 16.0 ± 0.1 | 16.1 ± 0.1 |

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
| bintrees | 16903.3 ± 463.5 | 19094.2 ± 932.6 |
| mapcache | 6241.7 ± 769.6 | 6761.1 ± 1229.5 |
| jsonloop | 1959.2 ± 240.7 | 2458.2 ± 389.9 |
| prodcons | 2422.3 ± 941.6 | 3633.8 ± 2035.8 |

## p99 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 15883.4 ± 393.7 | 17436.0 ± 476.7 |
| mapcache | 4985.3 ± 112.0 | 5411.0 ± 153.8 |
| jsonloop | 1243.3 ± 144.2 | 1760.4 ± 97.4 |
| prodcons | 1146.2 ± 41.4 | 1634.1 ± 39.2 |

## p99.9 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 16442.4 ± 431.9 | 18359.8 ± 478.9 |
| mapcache | 5572.8 ± 224.8 | 5905.5 ± 185.8 |
| jsonloop | 1677.0 ± 134.5 | 2178.4 ± 276.0 |
| prodcons | 1402.6 ± 201.6 | 2292.8 ± 587.4 |
