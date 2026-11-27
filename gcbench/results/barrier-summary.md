# gcbench summary (10 runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 1164.5 ± 14.0 | 1500.4 ± 56.5 |
| mapcache | 1096.3 ± 57.1 | 1287.4 ± 38.2 |
| jsonloop | 952.0 ± 15.7 | 1121.1 ± 10.8 |
| prodcons | 1143.8 ± 26.8 | 1405.4 ± 39.9 |

## Peak RSS (MiB)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 21.6 ± 0.1 | 23.6 ± 0.1 |
| mapcache | 51.7 ± 0.1 | 57.6 ± 0.1 |
| jsonloop | 16.2 ± 0.1 | 17.6 ± 0.1 |
| prodcons | 15.9 ± 0.1 | 17.2 ± 0.1 |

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
| bintrees | 17597.3 ± 1652.6 | 20066.5 ± 1308.4 |
| mapcache | 6680.0 ± 835.1 | 8147.5 ± 760.0 |
| jsonloop | 1899.2 ± 455.7 | 2225.5 ± 130.2 |
| prodcons | 2759.5 ± 1113.7 | 3228.3 ± 881.4 |

## p99 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 16241.6 ± 419.8 | 18170.8 ± 301.4 |
| mapcache | 5317.4 ± 231.1 | 6863.9 ± 209.5 |
| jsonloop | 1404.3 ± 97.6 | 1561.6 ± 95.5 |
| prodcons | 1112.6 ± 100.7 | 1638.6 ± 55.5 |

## p99.9 observed pause (us)

| benchmark | tinygo-immix | tinygo-immix-barrier |
|---|---|---|
| bintrees | 17010.9 ± 633.6 | 19568.3 ± 1114.2 |
| mapcache | 5906.7 ± 362.2 | 7411.0 ± 253.9 |
| jsonloop | 1734.2 ± 118.0 | 2097.4 ± 71.2 |
| prodcons | 1683.7 ± 521.4 | 2327.7 ± 458.6 |
