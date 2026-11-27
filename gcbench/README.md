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
