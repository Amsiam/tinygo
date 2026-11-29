# gcbench summary: immix, lxr before S1 and lxr with S1 (10 interleaved runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | immix | lxr-prev | lxr-s1 |
|---|---|---|---|
| bintrees | 1151.4 ± 16.9 | 794.3 ± 10.6 | 702.8 ± 10.3 |
| mapcache | 1024.4 ± 30.9 | 1405.8 ± 54.5 | 1441.3 ± 44.9 |
| jsonloop | 943.6 ± 27.0 | 1103.2 ± 12.0 | 1080.3 ± 10.1 |
| prodcons | 1226.7 ± 41.7 | 1500.9 ± 42.0 | 1470.3 ± 31.0 |

## Peak RSS (MiB)

| benchmark | immix | lxr-prev | lxr-s1 |
|---|---|---|---|
| bintrees | 21.7 ± 0.1 | 24.1 ± 0.1 | 24.1 ± 0.1 |
| mapcache | 51.7 ± 0.1 | 60.3 ± 0.1 | 60.3 ± 0.1 |
| jsonloop | 16.2 ± 0.1 | 17.7 ± 0.1 | 17.7 ± 0.1 |
| prodcons | 16.0 ± 0.1 | 17.5 ± 0.1 | 17.5 ± 0.1 |

## Collections

| benchmark | immix | lxr-prev | lxr-s1 |
|---|---|---|---|
| bintrees | 80.0 ± 0.0 | 81.0 ± 0.0 | 81.0 ± 0.0 |
| mapcache | 35.0 ± 0.0 | 36.1 ± 0.3 | 36.0 ± 0.0 |
| jsonloop | 25.0 ± 0.0 | 26.0 ± 0.0 | 26.0 ± 0.0 |
| prodcons | 108.0 ± 0.0 | 122.0 ± 0.0 | 122.0 ± 0.0 |

## Max observed pause (us)

| benchmark | immix | lxr-prev | lxr-s1 |
|---|---|---|---|
| bintrees | 17390.6 ± 1474.7 | 24414.9 ± 2761.3 | 22406.2 ± 1136.2 |
| mapcache | 5876.3 ± 459.2 | 18725.3 ± 1344.6 | 18476.6 ± 1006.5 |
| jsonloop | 2034.4 ± 244.9 | 4166.8 ± 332.0 | 4735.7 ± 1095.8 |
| prodcons | 2950.9 ± 1296.5 | 4676.3 ± 1286.8 | 3879.0 ± 432.0 |

## p99 observed pause (us)

| benchmark | immix | lxr-prev | lxr-s1 |
|---|---|---|---|
| bintrees | 15507.0 ± 431.0 | 11998.3 ± 675.1 | 12085.4 ± 731.6 |
| mapcache | 5106.4 ± 163.3 | 7802.0 ± 270.0 | 8039.2 ± 541.8 |
| jsonloop | 1351.2 ± 142.6 | 71.8 ± 3.0 | 71.4 ± 2.8 |
| prodcons | 1163.5 ± 38.8 | 1343.7 ± 226.8 | 1238.2 ± 78.0 |

## p99.9 observed pause (us)

| benchmark | immix | lxr-prev | lxr-s1 |
|---|---|---|---|
| bintrees | 16395.5 ± 562.9 | 14346.8 ± 1274.0 | 14179.0 ± 603.7 |
| mapcache | 5624.3 ± 264.2 | 10621.4 ± 1517.7 | 9931.0 ± 1125.1 |
| jsonloop | 1828.7 ± 112.7 | 124.1 ± 31.6 | 360.5 ± 664.2 |
| prodcons | 1597.9 ± 466.6 | 2479.7 ± 753.1 | 2173.4 ± 517.0 |
