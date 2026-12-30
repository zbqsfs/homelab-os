#!/usr/bin/env python3
"""Validate two finite observer reports locally. No data is sent anywhere."""

import argparse
from contextlib import contextmanager
import io
import json
import math
import os
import stat
import sys

COMMON = {"time", "phase", "elapsedSeconds", "elapsedNanos", "hostCPUPercent", "availableKiB", "freePercent", "stop"}
LIVE = {"rssKiB", "groupBytes", "throttledUsec", "singleCorePercent", "dbWalShmBytes"}
STOP = {"disk-below-20-percent", "counter-gap", "group-oom", "cpu-above-15-percent", "rss-above-300-MiB"}
STEP = 30
JITTER = 5
NS = 1_000_000_000
MAX_LINE = 2048


class Rejected(Exception):
    pass


def require(condition, reason="invalid-fields"):
    if not condition:
        raise Rejected(reason)


def unique(pairs):
    obj = {}
    for key, value in pairs:
        require(key not in obj)
        obj[key] = value
    return obj


def number(row, key, maximum, minimum=0, integer=True):
    x = row.get(key)
    require(type(x) is int or (not integer and type(x) is float))
    require(minimum <= x <= maximum)
    return x


def records(stream, duration):
    for _ in range(duration // STEP + 3):
        line = stream.readline(MAX_LINE + 1)
        if not line:
            return
        require(len(line) <= MAX_LINE and line.endswith(b"\n"), "invalid-frame")
        obj = json.loads(line.decode("utf-8"), object_pairs_hook=unique)
        require(type(obj) is dict)
        yield obj
    raise Rejected("too-many-records")


def cpu_stats(values):
    ordered = sorted(values)
    return {"sampleMean": round(math.fsum(values) / len(values), 3),
            "p95": round(ordered[math.ceil(len(values) * .95) - 1], 3),
            "max": round(ordered[-1], 3)}


def phase_report(stream, phase, duration):
    live = phase == "trial"
    allowed = COMMON | LIVE if live else COMMON
    host, core = [], []
    count = previous = first = elapsed = 0
    precise = False
    previous_ns = first_ns = 0
    low_space, low_memory = 100, 2**64
    prev_rss = max_rss = max_group = high_cpu = high_rss = 0
    first_throttle = throttle = 0
    db_start = db_end = None
    finished = None
    for row in records(stream, duration):
        require(finished is None and row.get("phase") == phase, "phase-or-order")
        if "finished" in row:
            require(set(row) == {"phase", "finished", "seconds"} and row["finished"] is True)
            finished = number(row, "seconds", 72 * 3600 + JITTER)
            require(duration <= finished <= duration + JITTER, "wrong-duration")
            require(count in (duration // STEP, duration // STEP + 1), "missing-samples")
            require(0 <= finished - elapsed <= STEP + JITTER, "missing-tail")
            if precise:
                require(count == duration // STEP + 1 and elapsed >= duration, "missing-end-sample")
            continue

        require(set(row) <= allowed)
        if "stop" in row:
            require(isinstance(row["stop"], str) and row["stop"] in STOP)
            raise Rejected("stop-marker")
        now = number(row, "time", 253402300799999, 1)
        elapsed = number(row, "elapsedSeconds", duration + JITTER)
        if not count:
            precise = "elapsedNanos" in row
        require(("elapsedNanos" in row) == precise, "mixed-timing")
        # Go evaluates sustained load using monotonic time. For legacy logs
        # use whole elapsed seconds, conservatively rejecting ties at the limit.
        elapsed_ns = elapsed * NS
        if precise:
            elapsed_ns = number(row, "elapsedNanos", (duration + JITTER) * NS)
            require(elapsed_ns // NS == elapsed, "inconsistent-timing")
        free = number(row, "freePercent", 100, integer=False)
        require(free >= 20, "disk-below-reserve")
        low_space = min(low_space, free)
        low_memory = min(low_memory, number(row, "availableKiB", 2**64 - 1, 1))
        if not count:
            require(elapsed_ns == 0 and "hostCPUPercent" not in row and "singleCorePercent" not in row)
            first, first_ns = now, elapsed_ns
        else:
            dt_ns = elapsed_ns - previous_ns
            require(abs(now - previous - STEP * 1000) <= JITTER * 1000, "sample-gap")
            require(abs(dt_ns - STEP * NS) <= JITTER * NS, "elapsed-gap")
            require(abs(elapsed_ns - count * STEP * NS) <= JITTER * NS, "cadence")
            require(abs((now - first) * 1_000_000 - (elapsed_ns - first_ns)) <= 2 * NS, "clock-change")
            host.append(number(row, "hostCPUPercent", 100, integer=False))

        if live:
            rss = number(row, "rssKiB", 2**64 - 1, 1)
            max_rss = max(max_rss, rss)
            max_group = max(max_group, number(row, "groupBytes", 2**64 - 1, 1))
            # An active observer must still have its main database.
            ticks = number(row, "throttledUsec", 2**64 - 1) if "throttledUsec" in row else 0
            db_end = number(row, "dbWalShmBytes", 2**64 - 1) if "dbWalShmBytes" in row else None
            if precise:
                require(db_end is not None and db_end > 0, "missing-history")
            if not count:
                first_throttle, db_start = ticks, db_end
            else:
                require(ticks >= throttle, "throttle-counter-reset")
                core.append(number(row, "singleCorePercent", 10000, integer=False))
                high_cpu = high_cpu + dt_ns if core[-1] > 15 else 0
                high_rss = high_rss + dt_ns if min(prev_rss, rss) > 300 * 1024 else 0
                require(high_cpu < 300 * NS, "sustained-cpu")
                require(high_rss < 60 * NS, "sustained-rss")
            prev_rss, throttle = rss, ticks
        previous, previous_ns = now, elapsed_ns
        count += 1

    require(finished is not None, "missing-finish")
    result = {"seconds": finished, "samples": count, "hostCPUPercent": cpu_stats(host),
              "timing": "monotonic-ns" if precise else "legacy-whole-seconds", "endSample": elapsed >= duration,
              "minAvailableKiB": low_memory, "minFreePercent": round(low_space, 3)}
    if live:
        result.update(singleCorePercent=cpu_stats(core), peakRSSKiB=max_rss,
                      peakGroupBytes=max_group, throttledUsecDelta=throttle - first_throttle,
                      dbWalShmStartBytes=db_start, dbWalShmEndBytes=db_end)
    return result, first, max(previous, first + finished * 1000)


def compare(baseline, trial, hours):
    base, _, end = phase_report(baseline, "baseline", 1800)
    live, start, _ = phase_report(trial, "trial", hours * 3600)
    require(start >= end, "overlapping-phases")
    delta = live["hostCPUPercent"]["sampleMean"] - base["hostCPUPercent"]["sampleMean"]
    return {"scope": "offline-reports-only", "baseline": base, "trial": live,
            "meanHostCPUChangePoints": round(delta, 3),
            "notice": "仅核对两份日志。未验证真实设备、业务健康、网络影响或生产适用性。"}


@contextmanager
def open_report(path):
    fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
    try:
        info = os.fstat(fd)
        require(stat.S_ISREG(info.st_mode) and info.st_size <= (18 << 20), "invalid-file")
        with os.fdopen(fd, "rb", closefd=False) as stream:
            yield stream
    finally:
        os.close(fd)


def self_test():
    def fixture(phase, seconds, start, precise=True):
        for elapsed in range(0, seconds + int(precise), STEP):
            row = dict(phase=phase, time=start + elapsed * 1000, elapsedSeconds=elapsed,
                       availableKiB=420000, freePercent=55.5)
            if precise:
                row["elapsedNanos"] = elapsed * NS
            if phase == "trial":
                row.update(groupBytes=4100000, rssKiB=3100, dbWalShmBytes=4096)
            if elapsed:
                row["hostCPUPercent"] = 13
                if phase == "trial":
                    row["singleCorePercent"] = 8
            yield row
        yield dict(phase=phase, seconds=seconds, finished=True)

    def stream(rows):
        return io.BytesIO(b"".join(json.dumps(r).encode() + b"\n" for r in rows))

    start = 1800000000000
    legacy_base = list(fixture("baseline", 1800, start, False))
    legacy = list(fixture("trial", 86400, start + 2000000, False))
    result = compare(stream(legacy_base), stream(legacy), 24)
    require(result["baseline"]["samples"] == 60 and not result["trial"]["endSample"])
    require(result["trial"]["timing"] == "legacy-whole-seconds")
    base = list(fixture("baseline", 1800, start))
    for hours in (72, 24):
        trial = list(fixture("trial", hours * 3600, start + 2000000))
        result = compare(stream(base), stream(trial), hours)
        require(result["trial"]["peakRSSKiB"] == 3100 and result["baseline"]["samples"] == 61)
        require(result["trial"]["timing"] == "monotonic-ns" and result["trial"]["endSample"])

    def reject(rows, reason=None):
        try:
            compare(stream(base), stream(rows), 24)
        except Rejected as exc:
            require(reason is None or str(exc) == reason, "self-test-wrong-reason")
            return
        raise Rejected("self-test-failed")

    reject(trial[:-1])
    reject(trial[:3] + trial[-1:])
    reject(trial[:2] + trial[3:])
    reject(trial + trial[-1:])
    reject(trial[:-2] + trial[-1:], "missing-end-sample")
    reject(trial[:1] + legacy[1:2] + trial[2:], "mixed-timing")
    reject(list(fixture("trial", 86400, start + 1799999)), "overlapping-phases")
    missing = trial.copy()
    missing[1] = trial[1].copy()
    del missing[1]["singleCorePercent"]
    reject(missing)
    try:
        next(records(io.BytesIO(b'{"time":1,"time":2}\n'), 1800))
    except Rejected:
        pass
    else:
        raise Rejected("self-test-failed")
    for idx, diff in [(-1, {"seconds": 120}), (2, {"stop": "group-oom"}),
                      (1, {"hostCPUPercent": float("nan")}), (1, {"time": start}),
                      (1, {"availableKiB": True}), (1, {"freePercent": 19}),
                      (0, {"elapsedNanos": 1}), (1, {"dbWalShmBytes": 0}),
                      (0, {"elapsedNanos": False}), (1, {"elapsedNanos": 31 * NS}),
                      (-2, {"elapsedNanos": 86400 * NS - 1, "elapsedSeconds": 86399}),
                      (0, {"label": "private"}), (1, {"command": "private"}),
                      (2, {"throttledUsec": 99})]:
        copy = trial.copy()
        copy[idx] = dict(copy[idx], **diff)
        reject(copy)
    for metric, limit, end, reason in (("rssKiB", 300 * 1024, 2, "sustained-rss"),
                                       ("singleCorePercent", 15, 10, "sustained-cpu")):
        first = 0 if metric == "rssKiB" else 1
        for rows in (legacy, trial):
            copy = rows.copy()
            for i in range(first, end + 1):
                copy[i] = dict(copy[i], **{metric: limit + 1})
            # The wall clock lags by 10 ms exactly when the limit is reached.
            copy[end]["time"] -= 10
            reject(copy, reason)
        # Wall time alone reaches the limit but monotonic time is 1 ns short.
        copy[end]["time"] += 10
        copy[end]["elapsedNanos"] -= 1
        copy[end]["elapsedSeconds"] -= 1
        compare(stream(base), stream(copy), 24)
        for i in range(first, end + 1):
            copy[i] = dict(trial[i], freePercent=20, **{metric: limit})
        compare(stream(base), stream(copy), 24)


class Parser(argparse.ArgumentParser):
    def error(self, message):
        self.exit(2, "Expected BASELINE.ndjson TRIAL.ndjson [--hours 24|72] or --self-test\n")


def main():
    parser = Parser(prog="observe-trial-report.py", allow_abbrev=False)
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument("--hours", choices=("24", "72"))
    parser.add_argument("files", nargs="*")
    args = parser.parse_args()
    try:
        if args.self_test:
            if args.files or args.hours:
                parser.error("")
            self_test()
            print('{"selfTest":"ok","scope":"synthetic-only"}')
            return 0
        if len(args.files) != 2:
            parser.error("")
        with open_report(args.files[0]) as base, open_report(args.files[1]) as trial:
            report = compare(base, trial, int(args.hours or 24))
        print(json.dumps(report, ensure_ascii=False, indent=2))
        return 0
    except Rejected as exc:
        reason = str(exc)
    except (OSError, ValueError, OverflowError, RecursionError):
        reason = "unreadable-or-invalid-json"
    print(json.dumps({"scope": "offline-reports-only", "error": reason}), file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
