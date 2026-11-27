# gcbench summary (10 runs per cell, mean ± sample stddev)

## Total runtime (ms)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 902.6 ± 42.5 | 989.6 ± 38.8 | 921.1 ± 27.3 | 1241.9 ± 11.2 |
| mapcache | 952.1 ± 34.8 | 1740.4 ± 77.7 | 1464.1 ± 75.7 | 1174.5 ± 78.4 |
| jsonloop | 783.9 ± 18.8 | 1123.0 ± 30.0 | 1039.2 ± 15.4 | 1020.0 ± 9.8 |
| prodcons | 1030.9 ± 21.1 | 2522.1 ± 50.3 | 2556.1 ± 118.7 | 1586.9 ± 49.9 |

## Peak RSS (MiB)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 27.5 ± 3.5 | 37.7 ± 0.1 | 37.7 ± 0.1 | 21.6 ± 0.1 |
| mapcache | 60.0 ± 0.4 | 50.2 ± 0.1 | 50.3 ± 0.1 | 92.0 ± 0.2 |
| jsonloop | 16.5 ± 3.9 | 37.6 ± 0.1 | 37.7 ± 0.1 | 16.2 ± 0.1 |
| prodcons | 22.7 ± 2.6 | 37.2 ± 0.1 | 37.1 ± 0.1 | 15.9 ± 0.1 |

## Collections

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 50.4 ± 0.5 | 41.0 ± 0.0 | 41.0 ± 0.0 | 81.0 ± 0.0 |
| mapcache | 24.0 ± 0.0 | 27.0 ± 0.0 | 28.0 ± 0.0 | 34.9 ± 3.4 |
| jsonloop | 21.0 ± 0.0 | 9.0 ± 0.0 | 9.0 ± 0.0 | 25.0 ± 0.0 |
| prodcons | 109.1 ± 0.3 | 33.0 ± 0.0 | 34.0 ± 0.0 | 109.0 ± 0.0 |

## Max observed pause (us)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 1106.1 ± 587.9 | 12283.5 ± 1813.7 | 8492.6 ± 506.0 | 18603.1 ± 886.5 |
| mapcache | 846.3 ± 925.9 | 20972.0 ± 2436.3 | 9594.6 ± 438.0 | 9081.8 ± 1902.3 |
| jsonloop | 192.6 ± 37.2 | 2792.0 ± 383.6 | 161.1 ± 37.1 | 2262.2 ± 521.0 |
| prodcons | 1288.0 ± 721.8 | 4613.9 ± 1489.4 | 3489.1 ± 1384.3 | 3077.7 ± 755.6 |

## p99 observed pause (us)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 370.0 ± 83.1 | 10018.6 ± 376.7 | 7178.7 ± 480.2 | 16994.5 ± 458.8 |
| mapcache | 129.2 ± 14.1 | 17382.7 ± 338.8 | 7164.0 ± 1022.7 | 5363.8 ± 274.0 |
| jsonloop | 90.9 ± 13.1 | 207.0 ± 254.3 | 70.5 ± 2.4 | 1530.8 ± 133.0 |
| prodcons | 298.3 ± 29.0 | 2568.8 ± 139.2 | 623.9 ± 527.0 | 1611.0 ± 219.8 |

## p99.9 observed pause (us)

| benchmark | go | tinygo-conservative | tinygo-precise | tinygo-immix |
|---|---|---|---|---|
| bintrees | 689.6 ± 198.5 | 11541.5 ± 1360.8 | 8303.3 ± 516.3 | 18071.3 ± 865.4 |
| mapcache | 403.3 ± 134.4 | 19155.4 ± 1001.4 | 8915.3 ± 570.9 | 7878.9 ± 395.5 |
| jsonloop | 142.9 ± 23.2 | 2371.5 ± 197.2 | 106.6 ± 23.0 | 1979.1 ± 149.8 |
| prodcons | 694.2 ± 255.1 | 3373.4 ± 256.4 | 2111.5 ± 1058.1 | 2494.8 ± 572.6 |
