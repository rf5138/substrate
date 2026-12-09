#!/usr/bin/env python3
"""Summary and charts for bench-first-answer.sh results.

Usage: plot-first-answer.py OUT_PREFIX first-answer-*.csv
Reads each CSV and its -phases.csv next to it. Writes OUT_PREFIX-summary.md,
OUT_PREFIX-boxplot.png and OUT_PREFIX-phases.png. Needs matplotlib and numpy.
"""
import csv
import os
import sys
from collections import defaultdict

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
import numpy as np  # noqa: E402

RUNTIMES = [
    ("firecracker", "Firecracker", "#e8743b"),
    ("firecracker-prewarm", "Firecracker,\nmemory prewarmed", "#2ca02c"),
    ("cloud-hypervisor", "Cloud Hypervisor", "#3b7de8"),
]
SKIP_PHASES = {"total"}
# Restore steps in the order the worker runs them.
PHASE_ORDER = ["prep", "bundles", "upper_join", "lowers", "durable", "tap", "vmm_launch", "mem_prewarm", "vm_restore",
               "resume", "agent_dial", "reseed", "egress", "wakeup_probe", "total"]


def ordered(names):
    return sorted(names, key=lambda n: (PHASE_ORDER.index(n) if n in PHASE_ORDER else len(PHASE_ORDER), n))


def load(paths):
    answers = defaultdict(list)  # runtime -> first_answer_ms
    creates = defaultdict(list)
    phases = defaultdict(lambda: defaultdict(list))  # runtime -> phase -> ms
    host = "unknown"
    for p in paths:
        with open(p) as f:
            for row in csv.DictReader(f):
                answers[row["runtime"]].append(int(row["first_answer_ms"]))
                creates[row["runtime"]].append(int(row["create_ms"]))
                host = row["host_type"]
        ph = p[: -len(".csv")] + "-phases.csv"
        if os.path.exists(ph):
            with open(ph) as f:
                for row in csv.DictReader(f):
                    phases[row["runtime"]][row["phase"]].append(int(row["ms"]))
    return host, answers, creates, phases


def five(v):
    return np.min(v), *np.percentile(v, [25, 50, 75]), np.max(v)


def summary_md(answers, creates, phases):
    out = ["| Runtime | Rounds | Min | Q1 | Median | Q3 | Max |", "| --- | --- | --- | --- | --- | --- | --- |"]
    for rt, name, _ in RUNTIMES:
        if rt in answers:
            lo, q1, med, q3, hi = five(answers[rt])
            out.append(f"| {name.replace(chr(10), ' ')} | {len(answers[rt])} | {lo:.0f} ms | {q1:.0f} ms | {med:.0f} ms | {q3:.0f} ms | {hi:.0f} ms |")
    out += ["", "Median `kubectl ate create` time:"]
    for rt, name, _ in RUNTIMES:
        if rt in creates:
            out.append(f"- {name.replace(chr(10), ' ')}: {np.median(creates[rt]):.0f} ms")
    out += ["", "Median worker restore phases (ms):", ""]
    names = ordered({p for rt in phases for p in phases[rt]})
    present = [(rt, name.replace(chr(10), " ")) for rt, name, _ in RUNTIMES if rt in phases]
    out.append("| Phase | " + " | ".join(n for _, n in present) + " |")
    out.append("| --- |" + " --- |" * len(present))
    for ph in names:
        cells = [f"{np.median(phases[rt][ph]):.0f}" if phases[rt].get(ph) else "-" for rt, _ in present]
        out.append(f"| {ph} | " + " | ".join(cells) + " |")
    return "\n".join(out) + "\n"


def boxplot(host, answers, out):
    present = [(rt, n, c) for rt, n, c in RUNTIMES if rt in answers]
    fig, (ax, hx) = plt.subplots(1, 2, figsize=(12, 4.6))
    vals = [answers[rt] for rt, _, _ in present]
    bp = ax.boxplot(vals, whis=(0, 100), widths=0.45, patch_artist=True, medianprops=dict(color="black", linewidth=2))
    rng = np.random.default_rng(0)
    for i, (patch, (_, _, c), v) in enumerate(zip(bp["boxes"], present, vals), start=1):
        patch.set_facecolor(c)
        patch.set_alpha(0.35)
        ax.scatter(i + rng.uniform(-0.12, 0.12, len(v)), v, s=12, color=c, alpha=0.7, zorder=3)
        ax.annotate(f"median {np.median(v):.0f} ms", (i + 0.27, np.median(v)), va="center", fontsize=9)
    ax.set_xticks(range(1, len(present) + 1), [f"{n}\n(n={len(v)})" for (_, n, _), v in zip(present, vals)])
    ax.set_ylabel("ms")
    ax.set_ylim(bottom=0)
    ax.grid(axis="y", alpha=0.3)
    ax.set_title(f"Five-number summary, {host}")
    allv = [x for v in vals for x in v]
    bins = np.arange(min(allv) // 25 * 25, max(allv) + 50, 25)
    for (rt, n, c), v in zip(present, vals):
        hx.hist(v, bins=bins, color=c, alpha=0.55, label=n, edgecolor="white")
        hx.axvline(np.median(v), color=c, linestyle="--", linewidth=1.5)
    hx.set_xlabel("ms (25 ms bins, dashed line: median)")
    hx.set_ylabel("rounds")
    hx.grid(axis="y", alpha=0.3)
    hx.legend()
    hx.set_title(f"Histogram, {host}")
    fig.suptitle("Time from creating an actor to its first answer", fontweight="bold")
    fig.tight_layout()
    fig.savefig(out, dpi=150)


def phase_chart(host, phases, out):
    present = [(rt, n) for rt, n, _ in RUNTIMES if rt in phases]
    if not present:
        return
    names = ordered({p for rt, _ in present for p in phases[rt]} - SKIP_PHASES)
    fig, ax = plt.subplots(figsize=(11, 1.6 + 0.9 * len(present)))
    cmap = plt.get_cmap("tab20")
    for y, (rt, n) in enumerate(present):
        left = 0.0
        for k, ph in enumerate(names):
            v = phases[rt].get(ph)
            if not v:
                continue
            w = float(np.median(v))
            ax.barh(y, w, left=left, color=cmap(k % 20), edgecolor="white", label=ph if y == 0 or ph not in phases[present[0][0]] else None)
            if w >= 15:
                ax.text(left + w / 2, y, f"{w:.0f}", ha="center", va="center", fontsize=8)
            left += w
    ax.set_yticks(range(len(present)), [n for _, n in present])
    ax.set_xlabel("ms (median of each phase)")
    ax.set_title(f"Worker restore phases for the first answer, {host}")
    handles, labels = ax.get_legend_handles_labels()
    seen = {}
    for h, l in zip(handles, labels):
        seen.setdefault(l, h)
    ax.legend(seen.values(), seen.keys(), loc="upper center", bbox_to_anchor=(0.5, -0.3), ncol=5, fontsize=8)
    ax.grid(axis="x", alpha=0.3)
    fig.tight_layout()
    fig.savefig(out, dpi=150)


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    prefix, paths = sys.argv[1], [p for p in sys.argv[2:] if not p.endswith("-phases.csv")]
    host, answers, creates, phases = load(paths)
    text = summary_md(answers, creates, phases)
    with open(f"{prefix}-summary.md", "w") as f:
        f.write(text)
    boxplot(host, answers, f"{prefix}-boxplot.png")
    phase_chart(host, phases, f"{prefix}-phases.png")
    print(text)


if __name__ == "__main__":
    main()
