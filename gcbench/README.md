# gcbench

Benchmarks for comparing the garbage collectors: `tinygo -gc=conservative`,
`-gc=precise`, `-gc=immix`, and standard Go.

| Program | What it stresses |
|---|---|
| `bintrees` | allocation rate: many short-lived binary trees plus one long-lived tree |
| `mapcache` | map with churn: mixed get/insert/delete of 64-512 byte values, bounded size |
| `jsonloop` | `encoding/json` marshal and unmarshal of structured records in a loop |
| `prodcons` | goroutines: 4 producers allocate messages, 4 consumers keep a window alive |

## Run

```
./run.py --runs 10                                   # everything (about 6 minutes)
./run.py --runs 1 --benchmarks bintrees --configs tinygo-immix
```

Needs `tinygo/build/tinygo` (see `../../build-tinygo.sh`) and Go. Output goes to
`results/raw.csv` (one row per run) and `results/summary.md` (mean ± sample
stddev per cell).

## How things are measured

* **Runtime, collections, allocation volume**: printed by the program itself
  (`probe/probe.go`) from `time.Now` and `runtime.MemStats`. Collections are the
  `NumGC` delta over the timed region, so they are counted the same way
  everywhere, but each collector decides for itself when to collect.
* **Pauses**: the stock TinyGo collectors report no pause times, so a probe
  goroutine sleeps 1 ms in a loop and records how late it wakes up. A
  stop-the-world pause stops the probe too, so this is the latency a program
  observes, identically for every collector. It is an upper bound on the pause
  itself (scheduler jitter is included) and it cannot see pauses shorter than a
  few microseconds. Percentiles are over all probe samples of one run, then
  averaged over runs.
* **Peak RSS**: `ru_maxrss` from `wait4`, identical for every collector.
* Every run checks that all collectors compute the same checksum.

## Caveats

* One machine, one OS, no CPU pinning or frequency control. Treat differences
  of a few percent as noise.
* The programs are small (about 1 s each); heap sizes are tens of MiB.
* Standard Go is a different runtime (concurrent GC, different scheduler), so it
  is a reference point, not a like-for-like comparison.
* The planned HTTP/JSON server benchmark is not written yet.

## Tuning experiments (Immix, 10 runs each, mean)

Two changes were tried after the first baseline, because the baseline showed the
map cache using 92 MiB (stock: 50) and binary-trees running twice as many
collections as the stock collectors.

| Variant | bintrees ms / RSS MiB / p99 us | mapcache ms / RSS MiB / p99 us |
|---|---|---|
| first baseline | 1242 / 21.6 / 16995 | 1175 / 92.0 / 5364 |
| hole search for medium objects + heap goal "free >= live" | 1225 / 28.8 / 25571 | 1356 / 69.0 / 5937 |
| hole search for medium objects only (**kept**) | 1169 / 21.7 / 16353 | 1091 / 51.6 / 5221 |

* **Kept: hole search for medium objects.** Values over 256 B can only use
  wholly free blocks (overflow allocation). A fragmented heap has plenty of free
  lines but no free block, so allocation failed and the heap grew. Looking for a
  hole that fits first removes that growth with no cost elsewhere.
* **Rejected: heap goal of free space >= live data** (Go's default). It halves the
  number of collections but raises memory use on three of four programs and
  lengthens p99 pauses (binary-trees 16 to 26 ms), with no runtime gain.
* A single early run suggested a large win from both changes (binary-trees
  987 ms). The 10-run mean did not confirm it; a run-to-run standard deviation
  of 170 ms on that program is why single runs should not be trusted.

Note: absolute times differ between measurement sessions (the same Go binaries
ran about 15% faster in the second session than in the first), so only compare
numbers inside one dataset.

## Write barrier overhead (M3)

`tinygo-immix-barrier` is Immix built with `-tags=gcbarrier`: the compiler
inserts a barrier before every pointer store (user code and the rest of the
runtime) and the collector marks the fields of surviving objects "unlogged", so
the slow path runs. Nothing consumes the log yet, so this measures the barrier's
own cost. Results (10 runs, same session): `results/barrier-summary.md`,
`results/barrier-raw.csv`.

| Program | barrier off (ms) | barrier on (ms) | overhead | p99 pause off / on (us) |
|---|---|---|---|---|
| bintrees | 1132.8 | 1265.8 | +11.7% | 15883 / 17436 |
| mapcache | 1024.5 | 1058.1 | +3.3% | 4985 / 5411 |
| jsonloop | 941.0 | 1036.2 | +10.1% | 1243 / 1760 |
| prodcons | 1325.2 | 1440.4 | +8.7% | 1146 / 1634 |

Peak RSS grows by under 0.7 MiB. The p99 pause grows 9 to 43% (the collector has
extra work: it sets the unlogged bits of every surviving object). Only the
compiler-inserted barrier is measured; the bulk barriers for the runtime's own
copies (`copy`, `append`, maps, channels) are not implemented yet, so this is a
lower bound. An earlier measurement, taken while the rest of the runtime was
still exempt from the barrier, gave +5.6% to +10.6%, the same within noise.
