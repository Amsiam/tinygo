# gcbench summary (10 runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 774.8 ± 21.4 | 891.4 ± 8.8 | 820.6 ± 11.7 | 1156.1 ± 100.5 |
| mapcache | 850.6 ± 16.4 | 1538.2 ± 13.7 | 1220.2 ± 60.9 | 1007.1 ± 56.4 |
| jsonloop | 719.0 ± 10.7 | 984.9 ± 9.1 | 954.1 ± 7.9 | 933.5 ± 4.5 |
| prodcons | 774.9 ± 11.0 | 2043.0 ± 45.2 | 2011.2 ± 35.2 | 1266.4 ± 33.2 |

## Peak RSS (MiB)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 29.1 ± 0.4 | 37.7 ± 0.1 | 37.7 ± 0.1 | 21.7 ± 0.1 |
| mapcache | 56.9 ± 3.9 | 50.2 ± 0.1 | 50.2 ± 0.1 | 51.7 ± 0.1 |
| jsonloop | 17.1 ± 3.9 | 37.7 ± 0.1 | 37.8 ± 0.1 | 16.2 ± 0.1 |
| prodcons | 23.1 ± 2.7 | 37.3 ± 0.1 | 37.3 ± 0.1 | 16.0 ± 0.1 |

## Collections

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 50.7 ± 0.5 | 41.0 ± 0.0 | 41.0 ± 0.0 | 80.0 ± 0.0 |
| mapcache | 24.2 ± 0.4 | 27.0 ± 0.0 | 28.0 ± 0.0 | 35.0 ± 0.0 |
| jsonloop | 21.0 ± 0.0 | 9.0 ± 0.0 | 9.0 ± 0.0 | 25.0 ± 0.0 |
| prodcons | 108.8 ± 0.4 | 33.0 ± 0.0 | 34.0 ± 0.0 | 108.0 ± 0.0 |

## Max observed pause (us)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 1068.2 ± 725.0 | 10204.2 ± 537.7 | 8155.9 ± 733.2 | 17909.7 ± 2635.9 |
| mapcache | 392.7 ± 220.8 | 18090.3 ± 701.9 | 8269.2 ± 964.4 | 6311.3 ± 1349.9 |
| jsonloop | 246.9 ± 269.3 | 2288.6 ± 168.0 | 338.0 ± 472.2 | 1779.4 ± 137.6 |
| prodcons | 1036.0 ± 711.3 | 3571.1 ± 1251.9 | 1316.3 ± 1032.3 | 3045.9 ± 975.5 |

## p99 observed pause (us)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 334.8 ± 105.6 | 9318.9 ± 162.8 | 6691.8 ± 197.2 | 16103.5 ± 1156.0 |
| mapcache | 122.9 ± 19.4 | 16196.0 ± 207.8 | 5471.6 ± 1055.5 | 4950.2 ± 181.1 |
| jsonloop | 109.1 ± 59.6 | 73.6 ± 3.6 | 71.7 ± 2.4 | 1237.5 ± 163.4 |
| prodcons | 255.3 ± 28.5 | 2051.3 ± 84.8 | 71.7 ± 5.9 | 1086.6 ± 68.5 |

## p99.9 observed pause (us)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 817.9 ± 542.4 | 9821.8 ± 139.9 | 7539.0 ± 287.8 | 16934.8 ± 1048.3 |
| mapcache | 243.4 ± 50.1 | 17083.8 ± 311.3 | 7357.6 ± 922.1 | 5560.9 ± 445.8 |
| jsonloop | 217.7 ± 272.2 | 2089.4 ± 188.5 | 140.8 ± 163.7 | 1726.3 ± 92.9 |
| prodcons | 487.7 ± 183.5 | 2703.3 ± 184.8 | 396.3 ± 224.1 | 1603.9 ± 716.7 |
