# gcbench

Benchmarks for comparing the garbage collectors: `tinygo -gc=conservative`,
`-gc=precise`, `-gc=immix`, and standard Go.

| Program | What it stresses |
|---|---|
| `bintrees` | allocation rate: many short-lived binary trees plus one long-lived tree |
| `mapcache` | map with churn: mixed get/insert/delete of 64-512 byte values, bounded size |
| `jsonloop` | `encoding/json` marshal and unmarshal of structured records in a loop |
| `prodcons` | goroutines: 4 producers allocate messages, 4 consumers keep a window alive |
| `cycles` | garbage that counting cannot free: rings of doubly linked nodes, a sliding window of 64 kept alive, so the dropped rings are cycles only a trace reclaims |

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

## Evaluation of all collectors, including `-gc=lxr` (step 4.4)

10 runs per cell, mean ± sample stddev, one session, `./run.py --runs 10`. Full
tables (runtime, RSS, collections, max, p99 and p99.9 pauses) are in
`results/eval44-summary.md`, every run in `results/eval44-raw.csv`.

Runtime (ms):

| benchmark | go | conservative | precise | immix | immix + barrier | lxr |
|---|---|---|---|---|---|---|
| bintrees | 917 ± 223 | 904 ± 13 | 854 ± 11 | 1182 ± 31 | 1620 ± 88 | 1414 ± 48 |
| mapcache | 868 ± 36 | 1591 ± 39 | 1264 ± 66 | 1044 ± 50 | 1213 ± 54 | 1363 ± 32 |
| jsonloop | 748 ± 3 | 1042 ± 18 | 1013 ± 21 | 984 ± 9 | 1203 ± 50 | 1234 ± 31 |
| prodcons | 973 ± 12 | 2462 ± 30 | 2397 ± 36 | 1372 ± 24 | 1732 ± 61 | 1767 ± 58 |

p99 observed pause (us):

| benchmark | go | conservative | precise | immix | immix + barrier | lxr |
|---|---|---|---|---|---|---|
| bintrees | 585 ± 626 | 9210 ± 149 | 7007 ± 284 | 15874 ± 433 | 20104 ± 1276 | 24375 ± 1209 |
| mapcache | 129 ± 25 | 16533 ± 294 | 5530 ± 956 | 5146 ± 147 | 6885 ± 240 | 9944 ± 454 |
| jsonloop | 88 ± 6 | 80 ± 15 | 71 ± 4 | 1448 ± 178 | 1883 ± 125 | 1781 ± 162 |
| prodcons | 291 ± 34 | 2485 ± 90 | 121 ± 57 | 1328 ± 33 | 2184 ± 323 | 2935 ± 149 |

What the numbers say:

* **`-gc=lxr` does not reduce pauses yet; it makes them longer.** Against plain
  immix its p99 is higher on all four programs (bintrees 24.4 ms against 15.9,
  mapcache 9.9 against 5.1, prodcons 2.9 against 1.3), and against immix with the
  barrier it is higher on three of four (jsonloop is level).
* **It is slower than plain immix on throughput on all four programs** (14% to
  36%). Against immix with the barrier alone it is faster on bintrees, slower on
  mapcache, and level on jsonloop and prodcons. Most of the cost is the barrier.
* Peak RSS of lxr is 1 to 9 MiB above plain immix (mapcache 60.3 against 51.7).
* The standard Go runtime has pauses 10 to 100 times shorter than any TinyGo
  collector here, because it collects concurrently.
* The precise collector has the shortest pauses of the TinyGo ones on jsonloop and
  prodcons (it collects rarely, 9 and 34 times, with a larger heap).

Why lxr has not won, as far as this evidence goes: every collection is still a
stop-the-world pause that does root scanning, the RC epoch, and a sweep of every
block. LXR's low pauses in the paper come from doing the count updates and the
sweep concurrently and from sweeping only young blocks; neither is built here. The
counts currently add work to the pause without removing any. This has not been
profiled: the split of a pause between root scan, log processing, promotion, dead
processing and sweep is not measured, so which part dominates is unknown.

Caveats: the pause is measured by a probe goroutine and includes scheduler jitter
(see above); the programs run about 1 s on heaps of tens of MiB; one machine; the
number of collections is counted by each collector in its own way (lxr counts
count-only collections too).

## After the block-level sweep (step 4.5)

The profile in `../../PROGRESS.md` (step 4.5) showed the sweep dominating an lxr
pause, and `-gc=lxr` now sweeps per block in count-only collections. Same method
(10 runs, one session; full tables in `results/eval45-summary.md`, raw data in
`results/eval45-raw.csv`). The immix columns are re-measured in this session, so
compare within the table, not with the table above.

Runtime (ms):

| benchmark | immix | immix + barrier | lxr before | lxr now |
|---|---|---|---|---|
| bintrees | 1226 ± 12 | 1595 ± 21 | 1414 ± 48 | **977 ± 9** |
| mapcache | 1040 ± 28 | 1212 ± 30 | 1363 ± 32 | 1400 ± 63 |
| jsonloop | 1005 ± 9 | 1200 ± 10 | 1234 ± 31 | 1162 ± 13 |
| prodcons | 1365 ± 20 | 1686 ± 26 | 1767 ± 58 | 1657 ± 31 |

p99 observed pause (us):

| benchmark | immix | immix + barrier | lxr before | lxr now |
|---|---|---|---|---|
| bintrees | 16710 ± 340 | 20213 ± 402 | 24375 ± 1209 | 16867 ± 288 |
| mapcache | 5147 ± 189 | 6876 ± 157 | 9944 ± 455 | 10104 ± 295 |
| jsonloop | 1522 ± 110 | 1872 ± 109 | 1781 ± 162 | **74 ± 2** |
| prodcons | 1331 ± 36 | 1977 ± 46 | 2935 ± 149 | 1863 ± 174 |

Max observed pause (us), lxr now against immix: bintrees 23386 against 17947,
mapcache 18830 against 6102, jsonloop 4609 against 2102, prodcons 5603 against
3262. Peak RSS is unchanged from the table above.

What changed in the picture:

* **bintrees**: lxr is now faster than plain immix (977 against 1226 ms, outside the
  spread) with the same p99 pause (16.9 against 16.7 ms). Its largest pause is
  still longer (23.4 against 17.9 ms).
* **jsonloop**: p99 pause 74 us against 1522 us for immix, about 20 times lower,
  because count-only collections there take about 0.4 ms each. The largest pause is
  worse (4.6 against 2.1 ms): that is a full collection, which costs more than an
  immix collection (a trace plus the RC epoch plus a per-object sweep).
* **prodcons**: faster than before (1657 against 1767 ms) but still slower than
  immix, and p99 is still higher (1863 against 1331 us).
* **mapcache**: no better. Its live data is large, so the pause is spent on live
  objects and on the RC log, not on dead ones; lxr is slower than immix (1400
  against 1040 ms) and its p99 is twice as long (10.1 against 5.1 ms).
* In every program the largest pause got worse than immix's, since it is the full
  collection. This design does not make full collections cheaper.

Not fixed, and where the time goes (from the phase profile, mean of 3 runs, pause
per program run): the RC log and decrement phases take 76 + 55 ms on bintrees, 132 +
47 ms on mapcache, 54 + 53 ms on prodcons; the sweep of a program with a lot of live
data (mapcache, 96 ms) still visits every live object. One attempted fix, testing
the value of a word before looking at its layout, changed none of these phases
(measured, then reverted), so the cost of those phases is not the layout lookup.

## After lazy sweeping (step 4.6)

`-gc=lxr` now leaves the sweep of a count-only collection to the allocator (see
`../../DESIGN.md` section 13 and `../../PROGRESS.md`, step 4.6). Same method, 10 runs,
one session; full tables in `results/eval46-summary.md`, raw data in
`results/eval46-raw.csv`. The immix column is re-measured in this session, so compare
within the table.

**Correction, added later:** the lazy-sweep column and `results/eval46-*` were
measured with a use-after-free that `a80b5b70` introduced and `24792441` fixed. All
release runs passed with matching checksums. I have not re-measured them with the fix.

Runtime (ms):

| benchmark | immix | lxr, block sweep (4.5) | lxr, lazy sweep |
|---|---|---|---|
| bintrees | 1130 ± 19 | 977 ± 9 | **778 ± 8** |
| mapcache | 1023 ± 45 | 1400 ± 63 | 1409 ± 45 |
| jsonloop | 944 ± 15 | 1162 ± 13 | 1101 ± 16 |
| prodcons | 1233 ± 23 | 1657 ± 31 | 1540 ± 27 |

p99 observed pause (us):

| benchmark | immix | lxr, block sweep (4.5) | lxr, lazy sweep |
|---|---|---|---|
| bintrees | 15583 ± 441 | 16867 ± 288 | **11049 ± 730** |
| mapcache | 5065 ± 138 | 10104 ± 295 | 7923 ± 288 |
| jsonloop | 1371 ± 117 | 74 ± 2 | **74 ± 5** |
| prodcons | 1229 ± 113 | 1863 ± 174 | 1329 ± 196 |

Max observed pause (us), lazy sweep against immix: bintrees 22925 against 16736,
mapcache 18445 against 5988, jsonloop 4223 against 1878, prodcons 4401 against 2847.
Peak RSS and the number of collections are the same as before the change (RSS 1.5 to
8.6 MiB above immix).

What lazy sweeping did, against the block sweep:

* **bintrees**: runtime 977 to 778 ms, now 31% below immix (1130 ms); p99 pause 16.9 to
  11.0 ms, now 29% below immix (15.6 ms).
* **mapcache**: p99 10.1 to 7.9 ms; runtime unchanged (1409 against 1400 ms). It is still
  slower than immix (1023 ms) and its p99 is still about 1.6 times immix's (5.1 ms).
* **prodcons**: runtime 1657 to 1540 ms and p99 1863 to 1329 us, which is level with
  immix's p99 (1229 us, spreads 113 and 196) but its runtime is still 25% above.
* **jsonloop**: runtime 1162 to 1101 ms; p99 74 us, about 18 times lower than immix's.
* The largest pause is still worse than immix's on every program: it is a full
  collection, which lazy sweeping does not change.

Where it stands: lxr is now clearly better than immix on bintrees (runtime and p99) and
on jsonloop (p99), roughly level on prodcons (p99), and worse on mapcache. What remains
in a count-only pause, from the phase profile, is the RC work: scanning log entries and
promoting objects (the part that has to be in the pause), and dead-object processing.

## After sweeping only young and dirty blocks (step S1)

A count-only collection of `-gc=lxr` now touches only the blocks that can have changed:
those an allocator took since their last sweep, and those where an object's count
reached zero or an object was freed (`../../DESIGN.md` section 14.5, following LXR
section 3.3.1). All other blocks keep their line marks and are not swept again.

Method, different from the sections above: the three variants ran interleaved in one
session. Each of 10 rounds ran all four benchmarks under immix, under `-gc=lxr` as of
the commit before S1 (built by the same compiler with `TINYGOROOT` pointing at that
commit's `src/`) and under `-gc=lxr` with S1, rotating the order. Full tables in
`results/eval-s1-summary.md`, raw data in `results/eval-s1-raw.csv`.

**Correction, added later:** both `-gc=lxr` variants in this section, including the
Table 7 figures below, ran with a use-after-free that `a80b5b70` introduced and
`24792441` fixed. All release runs passed with matching checksums. I have not
re-measured them with the fix.

Runtime (ms):

| benchmark | immix | lxr before S1 | lxr with S1 |
|---|---|---|---|
| bintrees | 1151 ± 17 | 794 ± 11 | **703 ± 10** |
| mapcache | 1024 ± 31 | 1406 ± 55 | 1441 ± 45 |
| jsonloop | 944 ± 27 | 1103 ± 12 | 1080 ± 10 |
| prodcons | 1227 ± 42 | 1501 ± 42 | 1470 ± 31 |

p99 observed pause (us):

| benchmark | immix | lxr before S1 | lxr with S1 |
|---|---|---|---|
| bintrees | 15507 ± 431 | 11998 ± 675 | 12085 ± 732 |
| mapcache | 5106 ± 163 | 7802 ± 270 | 8039 ± 542 |
| jsonloop | 1351 ± 143 | 72 ± 3 | 71 ± 3 |
| prodcons | 1164 ± 39 | 1344 ± 227 | 1238 ± 78 |

Max observed pause and p99.9 are in the summary. S1 did not change them beyond the
spread; jsonloop's p99.9 mean under S1 comes from one run at 2.2 ms (the other nine:
78 to 298 us). Peak RSS and the number of collections are the same before and with S1.

What S1 changed:

* **bintrees** runs 11% faster than before S1 (794 to 703 ms; the profiling builds
  below show the same, 810 to 725 ms), 39% below immix. S1 left 23% of its block
  visits alone.
* **mapcache, jsonloop, prodcons:** no clear change. mapcache is 35 ms slower, within
  one standard deviation. jsonloop and prodcons are about 2% faster here, but jsonloop
  was 15 ms slower in the profiling runs. S1 left almost no block alone in these three:
  the allocator took nearly every block between collections.
* **Pauses:** unchanged. After lazy sweeping, the pause already did little per block.
* I expected the opposite (bintrees little gain, mapcache more). The reason bintrees
  gains is, I infer but did not measure, that its untouched blocks are full of the
  long-lived tree, which every collection used to rebuild from the counts.

### What LXR's Table 7 reports

From `-tags=gcphases` builds, 5 alternating runs, means
(`results/eval-s1-table7.md`). Pauses here are the runtime's own measurement (start of
the collection to the world resumed), unlike the probe numbers above; the probe's
initial `runtime.GC()` is not counted. Reclaimed objects: *young* never received an
increment, *old* had their count fall to zero, *trace* were freed by a full collection
although their count was above zero (cycles, stuck counts, over-counts).

| benchmark | pauses/s | pause p50 / p95 (ms) | logged fields/ms (paper: Inc/ms) | young | old | trace | stuck |
|---|---|---|---|---|---|---|---|
| bintrees | 112 | 0.12 / 13.7 | 2.0 | 94.6% | 5.4% | 0.0% | 0.0% |
| mapcache | 26 | 7.8 / 9.6 | 1523 | 28.5% | 71.5% | 0.0% | 0.0% |
| jsonloop | 24 | 0.11 / 0.14 | 0.75 | 99.8% | 0.2% | 0.0% | 0.0% |
| prodcons | 83 | 1.13 / 1.73 | 334 | 87.8% | 12.2% | 0.0% | 0.0% |

Before S1 the pause p50 / p95 were 0.13 / 12.9, 7.85 / 10.4, 0.12 / 0.14 and
1.16 / 1.81 ms (the report stores means only, so differences under 10% are not read as
changes). Trace and stuck are 0.0% because the benchmarks make no cycles that survive a
collection and no 6-bit count saturates; the two counters were checked with a program
that does both (28,098 objects freed by the trace, one stuck count). The paper also
reports the share of pauses that start before the lazy decrements finish; decrements
still run inside the pause here (stages S3 and S4).

Block visits of count-only collections under S1 (young / only dirty / still stale /
left alone): bintrees 74.7 / 2.3 / 0.0 / 23.0%, mapcache 99.7 / 0.3 / 0.0 / 0.0%,
jsonloop 100 / 0 / 0 / 0%, prodcons 93.8 / 6.2 / 0.0 / 0.0%.

## After the survival trigger (step S2)

`-gc=lxr` now also starts a collection before the expected survivors make the pause
long: LXR's survival threshold with its decay predictor (section 3.2.1;
`src/runtime/gc_immix_trigger.go`, `../../DESIGN.md` section 14.6). The paper uses
128 MB. To choose a value, I compared 1, 2, 4, 8 and 128 MiB with immix and with
`-gc=lxr` before S2 (commit `b89a463b`).

Method: as for S1, all variants interleaved in one session, rotating the order: 10
rounds of release builds, then 5 rounds of `-tags=gcphases` builds for the pauses as
the runtime measures them (without the probe's initial `runtime.GC()`). Each
threshold was built from a copy of the sources with `rcSurvivalThreshold` changed.
Full tables in `results/eval-s2-summary.md` and `results/eval-s2-pauses.md`, raw data
of the release runs in `results/eval-s2-raw.csv`. All runs passed; each program gave
one checksum in all 70 release runs.

The rule, written before the runs: a value qualifies only if on every program its mean
runtime is at most 5% above before S2, and its mean p95 pause at most 10% above (or
less than 0.1 ms above). Of those, the shortest mapcache p95 pause wins (values within
10% count as equal, the larger one wins). If none shortens it by 10%, the default
stays 128 MB.

**Result: the default stays 128 MB.** Every smaller value breaks the runtime limit on
mapcache, and 1 and 2 MiB break it on bintrees too.

| mapcache | immix | before S2 | 1 MiB | 2 MiB | 4 MiB | 8 MiB | 128 MiB |
|---|---|---|---|---|---|---|---|
| runtime (ms) | 1021 ± 32 | 1413 ± 43 | 3899 ± 51 | 2761 ± 233 | 2024 ± 43 | 1660 ± 76 | 1426 ± 48 |
| collections | 35 | 36 | 574 | 280 | 136 | 64 | 36 |
| pause p95 (ms) | | 10.21 | 1.85 | 2.63 | 4.19 | 7.20 | 11.68 |
| pause max (ms) | | 18.85 | 7.48 | 9.63 | 6.96 | 14.22 | 18.78 |
| total pause (ms) | | 280 | 909 | 609 | 441 | 354 | 287 |

| bintrees | immix | before S2 | 1 MiB | 2 MiB | 4 MiB | 8 MiB | 128 MiB |
|---|---|---|---|---|---|---|---|
| runtime (ms) | 1150 ± 23 | 718 ± 26 | 1213 ± 33 | 949 ± 48 | 738 ± 32 | 735 ± 25 | 734 ± 9 |

jsonloop and prodcons run within 3.3% of before S2 at every value, and their p95
pauses are about the same or shorter. No value raises mean peak RSS by more than
0.1 MiB.

* **At 128 MB the trigger starts no collection** in these programs, whose heaps are
  far smaller: the collection counts are those before S2. At the default, S2 changes
  nothing for programs of this size.
* **Smaller values do shorten mapcache's pauses** (p95: 8 MiB 29% shorter, 4 MiB 59%,
  1 MiB 82%), but the program slows down by more than the extra pause time: at 4 MiB
  the total pause time rose by about 160 ms and the runtime by about 610 ms. The two
  come from different builds and runs, so compare them only roughly. I did not profile
  where the rest goes.
* **bintrees at 1 MiB** promotes 7.9 million objects instead of 2.0 million. With
  shorter epochs fewer objects die before their first collection, which raises the
  predicted survival rate and so shortens the next epochs: the feedback the design
  listed as a risk.
* **The pause limit was too tight for 5 runs.** By it, even 128 MiB fails on mapcache
  (p95 11.68 against 10.21 ms). A re-run of just those two builds, 20 interleaved runs
  each, gave 11.41 ± 1.86 ms with S2 and 12.44 ± 1.67 ms before it, with total pause
  times of 288 and 291 ms. Two groups of 5 runs of the same build differ by more than
  10% in mean p95 in 25% to 36% of random splits. This decided nothing, since every
  smaller value failed on runtime.
* Full collections change only on mapcache: 4 instead of 3 at 1 and 2 MiB.

## Lazy decrements and the batch size (step S3.2)

Since S3.1 (a6c90eba), `-gc=lxr` applies a collection's decrements after the pause,
in batches that allocation slow paths run (1024 units by default). S3.2 measures
batches of 256, 1024 and 4096. Variants: S2 is the `-gc=lxr` runtime of fb255a7b,
which applies all decrements in the pause. The others are the runtime of 1965c0ef,
where only `gcLazyBudget` differs. immix is also from 1965c0ef. One compiler built
all of them. 30 interleaved rounds. For mapcache and bintrees 30 more rounds were
added, because the rule below says to add them when a deciding 95% interval contains
the limit (b4096 on mapcache). Same checksums everywhere, no failed runs. Runtime and
peak RSS come from release builds, the rest from `-tags=gcphases` builds (their
runtime was 0.97 to 1.05 of the release one). Percentiles are pooled over runs, and
each run's first pause is left out.

Runtime, mean ms (ratio to S2, 95% bootstrap interval):

| benchmark | immix | S2 | 256 | 1024 | 4096 |
|---|---|---|---|---|---|
| bintrees | 1224 | 765 | 768 (1.00 [0.99, 1.02]) | 773 (1.01 [0.99, 1.03]) | 778 (1.02 [0.99, 1.04]) |
| mapcache | 1076 | 1514 | 1734 (**1.15** [1.10, 1.19]) | 1719 (**1.14** [1.09, 1.19]) | 1693 (**1.12** [1.07, 1.17]) |
| jsonloop | 1011 | 1163 | 1169 (1.01) | 1157 (1.00) | 1166 (1.00) |
| prodcons | 1312 | 1608 | 1625 (1.01) | 1602 (1.00) | 1620 (1.01) |

Peak RSS is within 0.2% of S2 in every case.

Pauses, S2 → 1024 (256 and 4096 are within 0.3 ms of 1024 on every p50 and p95):

| benchmark | pause p50 ms | pause p95 ms | pause plus leftover work per run, ms | pauses starting with work left |
|---|---|---|---|---|
| bintrees | 0.14 → 0.13 | 14.8 → 8.4 | 219 → 140 | 1.2% |
| mapcache | 8.0 → 6.3 | 14.8 → 11.4 | 295 → 243 | 3.8% |
| jsonloop | 0.13 → 0.11 | 0.22 → 0.20 | 8.2 → 7.6 | 3.8% |
| prodcons | 1.4 → 0.73 | 2.3 → 1.3 | 179 → 102 | 0.8% |

* Every pause that started with work left was a retry: the same allocation failed
  again right after a collection, before any batch could run. No batch size can
  change these.
* Batches (p95 / worst, us): 256: 12–34 / 2057; 1024: 34–129 / 2485; 4096:
  39–434 / 2494. Worst batches of about 2 ms occur at every size. At 256, bintrees had
  720 allocations over 60 runs that had to finish all the queued decrements (up to
  6.8 ms); 1024 and 4096 had 60, all under 10 us.
* Barrier slow paths: about 1,300 per ms on mapcache and 300 on prodcons, near zero
  elsewhere. Reclaimed objects: 28% young on mapcache (72% by decrements), 88% to
  99.8% young elsewhere; the full trace reclaimed 0.0%. No stuck counts.

**Choice.** The rule, written before measuring: among the sizes that keep every
benchmark within 5% of S2's runtime, take the smallest that leaves work over in at
most 5% of pauses; if no size keeps the runtime within 5%, stop for a decision.
**No size does**: mapcache is 12% to 15% slower. The default stays 1024 until that
is decided. (S3.1's profile at 1024 found that mapcache sweeps about twice as many
blocks as before: the allocator sweeps new blocks while decrements are pending, then
sweeps them again once the queue empties. 256 and 4096 were not profiled.)
