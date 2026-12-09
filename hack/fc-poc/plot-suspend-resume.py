#!/usr/bin/env python3
"""Five-number summary, box plots and histograms from bench-suspend-resume.sh CSVs.

Usage: plot-suspend-resume.py OUT_PREFIX bench-*.csv
Writes OUT_PREFIX-summary.md, OUT_PREFIX-boxplot.png and OUT_PREFIX-histogram.png.
Needs matplotlib and numpy (pip install matplotlib numpy).
"""
import csv
import sys
from collections import defaultdict

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
import numpy as np  # noqa: E402

METRICS = [("suspend_ms", "Suspend"), ("resume_ms", "Resume")]
RUNTIMES = [
    ("firecracker", "Firecracker", "#e8743b"),
    ("firecracker-containerd", "Firecracker,\ncontainerd guest", "#2ca02c"),
    ("cloud-hypervisor", "Cloud Hypervisor", "#3b7de8"),
]


def load(paths):
    data = defaultdict(lambda: defaultdict(list))  # host -> runtime -> metric -> values
    for p in paths:
        with open(p) as f:
            for row in csv.DictReader(f):
                for m, _ in METRICS:
                    data[row["host_type"]].setdefault(row["runtime"], defaultdict(list))[m].append(int(row[m]))
    return data


def five(v):
    return np.min(v), *np.percentile(v, [25, 50, 75]), np.max(v)


def summary_md(data):
    lines = ["| Host | Runtime | Metric | Rounds | Min | Q1 | Median | Q3 | Max |",
             "| --- | --- | --- | --- | --- | --- | --- | --- | --- |"]
    for host in sorted(data):
        for m, label in METRICS:
            for rt, name, _ in RUNTIMES:
                if rt in data[host]:
                    v = data[host][rt][m]
                    lo, q1, med, q3, hi = five(v)
                    lines.append(f"| {host} | {name.replace(chr(10), ' ')} | {label} | {len(v)} | {lo:.0f} ms | {q1:.0f} ms | "
                                 f"{med:.0f} ms | {q3:.0f} ms | {hi:.0f} ms |")
    return "\n".join(lines) + "\n"


def boxplot(data, out):
    hosts = sorted(data)
    fig, axes = plt.subplots(len(hosts), len(METRICS), figsize=(12, 4.6 * len(hosts)), squeeze=False)
    rng = np.random.default_rng(0)
    for hi, host in enumerate(hosts):
        for mi, (m, label) in enumerate(METRICS):
            ax = axes[hi][mi]
            present = [(rt, name, c) for rt, name, c in RUNTIMES if rt in data[host]]
            vals = [data[host][rt][m] for rt, _, _ in present]
            bp = ax.boxplot(vals, whis=(0, 100), widths=0.45, patch_artist=True,
                            medianprops=dict(color="black", linewidth=2))
            for patch, (_, _, c) in zip(bp["boxes"], present):
                patch.set_facecolor(c)
                patch.set_alpha(0.35)
            for i, ((_, _, c), v) in enumerate(zip(present, vals), start=1):
                ax.scatter(i + rng.uniform(-0.12, 0.12, len(v)), v, s=12, color=c, alpha=0.7, zorder=3)
                ax.annotate(f"median {np.median(v):.0f} ms", (i + 0.27, np.median(v)), va="center", fontsize=9)
            ax.set_xticks(range(1, len(present) + 1), [f"{n}\n(n={len(v)})" for (_, n, _), v in zip(present, vals)])
            ax.set_title(f"{label}, {host}")
            ax.set_ylabel("ms")
            ax.set_ylim(bottom=0)
            ax.grid(axis="y", alpha=0.3)
    fig.suptitle("Suspend and resume time per round", fontweight="bold")
    fig.text(0.5, 0.01, "Box: first to third quartile. Line: median. Whiskers: min and max. Dots: individual rounds.",
             ha="center", fontsize=9)
    fig.tight_layout(rect=(0, 0.03, 1, 1))
    fig.savefig(out, dpi=150)


def histogram(data, out, bin_ms=10):
    hosts = sorted(data)
    fig, axes = plt.subplots(len(hosts), len(METRICS), figsize=(10, 3.8 * len(hosts)), squeeze=False)
    for hi, host in enumerate(hosts):
        for mi, (m, label) in enumerate(METRICS):
            ax = axes[hi][mi]
            allv = [x for rt, _, _ in RUNTIMES if rt in data[host] for x in data[host][rt][m]]
            bins = np.arange(min(allv) // bin_ms * bin_ms, max(allv) + bin_ms + 1, bin_ms)
            for rt, name, c in RUNTIMES:
                if rt in data[host]:
                    v = data[host][rt][m]
                    ax.hist(v, bins=bins, color=c, alpha=0.55, label=name, edgecolor="white")
                    ax.axvline(np.median(v), color=c, linestyle="--", linewidth=1.5)
            ax.set_title(f"{label}, {host}")
            ax.set_xlabel(f"ms ({bin_ms} ms bins, dashed line: median)")
            ax.set_ylabel("rounds")
            ax.grid(axis="y", alpha=0.3)
            ax.legend()
    fig.suptitle("Suspend and resume time per round", fontweight="bold")
    fig.tight_layout()
    fig.savefig(out, dpi=150)


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    prefix, paths = sys.argv[1], sys.argv[2:]
    data = load(paths)
    with open(f"{prefix}-summary.md", "w") as f:
        f.write(summary_md(data))
    boxplot(data, f"{prefix}-boxplot.png")
    histogram(data, f"{prefix}-histogram.png")
    print(summary_md(data))


if __name__ == "__main__":
    main()
