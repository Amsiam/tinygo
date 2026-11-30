#!/usr/bin/env python3
"""Build and run the gc benchmarks under several collectors and summarise them.

  ./run.py --runs 10                    # everything
  ./run.py --runs 1 --benchmarks bintrees --configs tinygo-immix

Configs: go (standard Go), tinygo-conservative, tinygo-precise, tinygo-immix,
tinygo-immix-barrier (immix with the write barrier on; nothing consumes the log),
tinygo-lxr (immix + barrier + reference counting, -gc=lxr).
Peak RSS comes from wait4's rusage, so it is measured identically for all
configs. Everything else is printed by the benchmark itself (probe/probe.go).
"""
import argparse, csv, os, re, statistics, subprocess, sys

HERE = os.path.dirname(os.path.abspath(__file__))
TINYGO = os.path.join(HERE, "..", "build", "tinygo")
ALL_BENCH = ["bintrees", "mapcache", "jsonloop", "prodcons", "cycles"]
ALL_CONFIGS = ["go", "tinygo-conservative", "tinygo-precise", "tinygo-immix", "tinygo-immix-barrier", "tinygo-lxr"]
METRICS = ["ms", "gcs", "maxpause_us", "p99_us", "p999_us", "alloc_mb", "rss_mb"]

def env():
    e = dict(os.environ)
    e.pop("LD_LIBRARY_PATH", None)
    e["GOTOOLCHAIN"] = "go1.26.0"
    return e

def build(cfg, bench, outdir):
    out = os.path.join(outdir, f"{cfg}-{bench}")
    if cfg == "go":
        cmd = ["go", "build", "-o", out, f"./{bench}"]
    else:
        gc = cfg.split("-", 1)[1]
        tags = []
        if gc.endswith("-barrier"):  # immix with the write barrier compiled in
            gc, tags = gc[: -len("-barrier")], ["-tags=gcbarrier"]
        cmd = [TINYGO, "build", "-gc=" + gc] + tags + ["-o", out, f"./{bench}"]
    r = subprocess.run(cmd, cwd=HERE, env=env(), capture_output=True, text=True)
    if r.returncode != 0:
        sys.exit(f"build failed: {' '.join(cmd)}\n{r.stderr}")
    return out

def run_once(binary):
    p = subprocess.Popen([binary], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    out = p.stdout.read()
    _, status, ru = os.wait4(p.pid, 0)
    p.returncode = status
    m = re.search(r"^RESULT (.*)$", out, re.M)
    if not m or status != 0:
        return None, out
    kv = dict(x.split("=", 1) for x in m.group(1).split())
    row = {k: float(kv[k]) for k in ("ms", "gcs", "maxpause_us", "p99_us", "p999_us", "alloc_mb")}
    row["sum"] = kv["sum"]
    row["rss_mb"] = ru.ru_maxrss / 1024.0  # Linux reports KiB
    return row, out

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--runs", type=int, default=10)
    ap.add_argument("--benchmarks", nargs="*", default=ALL_BENCH)
    ap.add_argument("--configs", nargs="*", default=ALL_CONFIGS)
    ap.add_argument("--results", default=os.path.join(HERE, "results"))
    a = ap.parse_args()
    os.makedirs(a.results, exist_ok=True)
    bindir = os.path.join(a.results, "bin")
    os.makedirs(bindir, exist_ok=True)

    rows, bad = [], 0
    for bench in a.benchmarks:
        checksums = {}
        for cfg in a.configs:
            binary = build(cfg, bench, bindir)
            for i in range(a.runs):
                row, out = run_once(binary)
                if row is None:
                    bad += 1
                    print(f"FAILED {cfg} {bench} run {i}: {out.strip()[-200:]}", file=sys.stderr)
                    continue
                checksums.setdefault(row["sum"], set()).add(cfg)
                rows.append({"benchmark": bench, "config": cfg, "run": i, **row})
            print(f"done {bench} {cfg}", file=sys.stderr, flush=True)
        if len(checksums) > 1:
            print(f"WARNING: {bench} checksums differ between configs: {checksums}", file=sys.stderr)

    with open(os.path.join(a.results, "raw.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, ["benchmark", "config", "run"] + METRICS + ["sum"])
        w.writeheader()
        w.writerows(rows)

    lines = [f"# gcbench summary ({a.runs} runs per cell, mean ± sample stddev)", ""]
    for metric, title in [("ms", "Total runtime (ms)"), ("rss_mb", "Peak RSS (MiB)"),
                          ("gcs", "Collections"), ("maxpause_us", "Max observed pause (us)"),
                          ("p99_us", "p99 observed pause (us)"), ("p999_us", "p99.9 observed pause (us)")]:
        lines += [f"## {title}", "", "| benchmark | " + " | ".join(a.configs) + " |",
                  "|---|" + "---|" * len(a.configs)]
        for bench in a.benchmarks:
            cells = []
            for cfg in a.configs:
                v = [r[metric] for r in rows if r["benchmark"] == bench and r["config"] == cfg]
                if not v:
                    cells.append("n/a")
                elif len(v) == 1:
                    cells.append(f"{v[0]:.1f}")
                else:
                    cells.append(f"{statistics.mean(v):.1f} ± {statistics.stdev(v):.1f}")
            lines.append(f"| {bench} | " + " | ".join(cells) + " |")
        lines.append("")
    with open(os.path.join(a.results, "summary.md"), "w") as f:
        f.write("\n".join(lines))
    print("\n".join(lines))
    if bad:
        print(f"{bad} runs failed", file=sys.stderr)
        sys.exit(1)

if __name__ == "__main__":
    main()
