import csv
import glob
import os
import sys

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
from matplotlib.ticker import FuncFormatter, NullFormatter  # noqa: E402

ARMS = [
    ("heap17", "heap (PG 17)", "#257de0"),
    ("oriole17", "OrioleDB (PG 17)", "#f47230"),
    ("heap19", "heap (PG 19)", "#00b894"),
]
TEXT, MUTED, GRID, HOLD = "#191919", "#666666", "#e6e6e6", "#f2f2f2"
ORIOLE_PAGE_BYTES = 8192
MB = 1_000_000
LABEL_FONT_PT = 9


def latest_run(results, arm):
    files = sorted(glob.glob(os.path.join(results, f"{arm}-*.csv")))
    if not files:
        return None
    with open(files[-1]) as f:
        return list(csv.DictReader(f))


def minutes(row):
    return int(row["elapsed_s"]) / 60


def jobs_tick(v, _):
    if v >= 1_000_000:
        return f"{v / 1_000_000:g}M"
    if v >= 1000:
        return f"{v / 1000:g}k"
    return f"{v:g}"


def backlog(arm, row):
    return int(row["backlog"])


def claim_p99(arm, row):
    return float(row["claim_p99_ms"])


def queue_size_mb(arm, row):
    if arm == "oriole17":
        return int(row["tree_pages"]) * ORIOLE_PAGE_BYTES / MB
    return (int(row["table_bytes"]) + int(row["index_bytes"])) / MB


def undo_mb(arm, row):
    return int(row["undo_retained_bytes"]) / MB


def style(ax, title, ylabel, log, ytick):
    ax.set_title(title, loc="left", color=TEXT, fontsize=12, pad=24)
    ax.set_xlabel("minutes", color=MUTED)
    ax.set_ylabel(ylabel, color=MUTED)
    if log:
        ax.set_yscale("log")
        ax.yaxis.set_major_formatter(FuncFormatter(lambda v, _: f"{v:g}"))
        ax.yaxis.set_minor_formatter(NullFormatter())
    if ytick:
        ax.yaxis.set_major_formatter(FuncFormatter(ytick))
    ax.grid(axis="y", color=GRID, linewidth=0.8)
    ax.tick_params(which="both", colors=MUTED, length=0)
    for side in ("top", "right", "left"):
        ax.spines[side].set_visible(False)
    ax.spines["bottom"].set_color(GRID)


def shade_hold(ax, rows):
    held = [minutes(r) for r in rows if r["holding"] == "true"]
    if not held:
        return
    ax.axvspan(min(held), max(held), color=HOLD, zorder=0)
    ax.text(min(held) + 0.5, 1.01, "long transaction open", transform=ax.get_xaxis_transform(),
            color=MUTED, fontsize=9, va="bottom")


def label_ends(ax, ends):
    min_gap_px = LABEL_FONT_PT * ax.figure.dpi / 72 * 1.2
    to_px = ax.transData.transform
    to_data = ax.transData.inverted().transform
    placed = []
    for x, y, label in sorted(ends, key=lambda e: to_px((e[0], e[1]))[1]):
        px, py = to_px((x, y))
        if placed and py - placed[-1] < min_gap_px:
            py = placed[-1] + min_gap_px
        placed.append(py)
        ax.annotate(label, to_data((px, py)), xytext=(6, 0), textcoords="offset points",
                    color=TEXT, fontsize=LABEL_FONT_PT, va="center", annotation_clip=False)


def chart(runs, value, title, ylabel, path, log=False, ytick=None, ymax=None):
    fig, ax = plt.subplots(figsize=(8.5, 4.4), dpi=160)
    style(ax, title, ylabel, log, ytick)
    ends = []
    peak, peak_x = 0, 0
    for arm, label, color, rows in runs:
        xs = [minutes(r) for r in rows]
        ys = [value(arm, r) for r in rows]
        ax.plot(xs, ys, color=color, linewidth=2, label=label, solid_capstyle="round")
        ends.append((xs[-1], ys[-1], label))
        top = max(range(len(ys)), key=ys.__getitem__)
        if ys[top] > peak:
            peak, peak_x = ys[top], xs[top]
    shade_hold(ax, runs[0][3])
    if ymax:
        ax.set_ylim(0, ymax)
    if ymax and peak > ymax:
        ax.text(peak_x - 1, 0.97, f"peaks at {peak:,.0f}, off the chart", transform=ax.get_xaxis_transform(),
                ha="right", va="top", color=MUTED, fontsize=LABEL_FONT_PT)
    fig.canvas.draw()
    label_ends(ax, ends)
    if len(runs) > 1:
        ax.legend(frameon=False, loc="upper left", labelcolor=TEXT, fontsize=9)
    fig.tight_layout()
    fig.savefig(path, facecolor="white")
    plt.close(fig)


def main(results):
    runs = [(arm, label, color, rows) for arm, label, color in ARMS
            if (rows := latest_run(results, arm))]
    if not runs:
        sys.exit(f"no runs found in {results}")
    chart(runs, backlog, "Jobs waiting in the queue", "jobs", os.path.join(results, "backlog.png"),
          ytick=jobs_tick)
    interval_s = int(runs[0][3][0]["elapsed_s"])
    chart(runs, lambda arm, row: int(row["claims"]) / interval_s,
          "Jobs claimed per second (500 arrive every second)", "jobs a second",
          os.path.join(results, "throughput.png"), ymax=1000)
    chart(runs, claim_p99, "Time to claim one job (p99)", "ms, log scale",
          os.path.join(results, "claim_p99.png"), log=True)
    chart(runs, queue_size_mb, "Size of the jobs table and its indexes", "MB",
          os.path.join(results, "size.png"))
    oriole = [r for r in runs if r[0] == "oriole17"]
    if oriole:
        chart(oriole, undo_mb, "OrioleDB undo kept for the open snapshot", "MB",
              os.path.join(results, "undo.png"))


if __name__ == "__main__":
    main(sys.argv[1] if len(sys.argv) > 1 else "results")
