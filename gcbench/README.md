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
inserts a barrier before every pointer store and a bulk barrier before every
`memcpy`/`memmove`/`memset` (so `copy`, `append`, maps, channels and the
runtime's own copies are covered too), and the collector marks the fields of
surviving objects "unlogged", so the slow path runs. Nothing consumes the log
yet, so this measures the barrier's own cost. Results (10 runs, same session):
`results/barrier-summary.md`, `results/barrier-raw.csv`.

| Program | barrier off (ms) | barrier on (ms) | overhead | peak RSS off / on (MiB) |
|---|---|---|---|---|
| bintrees | 1164.5 | 1500.4 | +28.8% | 21.6 / 23.6 |
| mapcache | 1096.3 | 1287.4 | +17.4% | 51.7 / 57.6 |
| jsonloop | 952.0 | 1121.1 | +17.8% | 16.2 / 17.6 |
| prodcons | 1143.8 | 1405.4 | +22.9% | 15.9 / 17.2 |

These are the numbers after steps 4.0 (barrier/store race fix) and 4.1 (layout
table). Same-session measurements of the committed 4.0 tree (barrier on): bintrees
1389.8, mapcache 1287.7, jsonloop 1119.4, prodcons 1339.2 ms, i.e. +17.6% to
+21.0%. So 4.0's two thread-local stores per barrier cost a few points over the
earlier +8.8% to +18.3%, and 4.1 adds about 5 to 8 points on the allocation-heavy
programs (bintrees, prodcons) and nothing measurable on mapcache and jsonloop.
The extra RSS is the layout ids (2 bytes per 16 byte granule that holds an object,
decision D1). The previous "overhead" table is superseded; its numbers are in
git history.

p99 pauses are within +-10% of the barrier-off runs in this session.

How the numbers moved while the barrier was completed (overhead on the same four
programs, barrier on vs off): compiler-inserted stores only, with the rest of the
runtime exempt: +3% to +11%. Adding bulk barriers for range writes, with an
out-of-line call: +11.9% to +32.8%. Inlining a fast path for short ranges (this
table): +8.8% to +18.3%. The first figures were low only because `copy`, `append`
and the runtime's own copies were not covered yet.

Caveats:
* The jsonloop "barrier off" run is about 100 to 190 ms slower than the same
  program in other sessions (about 1000 to 1070 ms), which makes this session's
  difference meaningless for that row. Read it as roughly 0 to +10%.
* Since step 4.1 only the pointer words of a surviving object are marked unlogged,
  so the bulk barrier no longer logs integer words. That saved less than the
  layout bookkeeping costs on these four programs.
* This is a lower bound for a complete collector: the barrier's work in a
  reference-counting collector (processing the log) is not measured here.
