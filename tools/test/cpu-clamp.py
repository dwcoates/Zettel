#!/usr/bin/env python3
"""Print whether a CPU clamp holds a process: `unclamped`, or the clamped threads.

A clamp set from outside (the launchd service that starts a merge gate, a
`taskpolicy`) caps every process it starts at utility's priority 20. What is
read is each thread's BASE priority and the ceiling its QoS clamp sets
(libproc's PROC_PIDTHREADINFO pth_priority and pth_maxpriority), never
`ps -o pri`: that is the scheduler's current priority, which decays with CPU
use, so a 20 there cannot tell a clamp from a busy process. Neither of these
moves with load; a utility clamp pins both at 20 (measured 2026-11-17:
`taskpolicy -c utility` reads base 20, max 20; `nice -n 19` alone reads base
31, max 63; the merge gate's launchd test service, then ProcessType Standard,
read 20, 20).

tools/test/test-background.sh asserts the answer of its own process, and testrun
keys that harness on it (tools/test/runner/roster, HostFacts), so a pass made without a
clamp is never reused under one.

No clamp of this kind exists on any other system, where the answer is
`unclamped`.
"""

import argparse
import ctypes
import os
import struct
import sys

UTILITY_PRIORITY = 20
PROC_PIDTHREADINFO = 5
PROC_PIDLISTTHREADS = 6
MAX_THREADS = 256


def thread_priorities(pid: int) -> list[tuple[int, int]]:
    """Each thread of PID's base priority and the ceiling its clamp sets."""
    libproc = ctypes.CDLL("/usr/lib/libproc.dylib")
    handles = ctypes.create_string_buffer(8 * MAX_THREADS)
    n = libproc.proc_pidinfo(pid, PROC_PIDLISTTHREADS, ctypes.c_uint64(0), handles, len(handles))
    if n < 8:  # no whole thread: an empty answer would read as unclamped
        sys.exit(f"cpu-clamp: PROC_PIDLISTTHREADS on pid {pid} returned {n}")
    out: list[tuple[int, int]] = []
    for i in range(n // 8):
        handle = struct.unpack_from("<Q", handles.raw, i * 8)[0]
        info = ctypes.create_string_buffer(512)
        m = libproc.proc_pidinfo(pid, PROC_PIDTHREADINFO, ctypes.c_uint64(handle), info, len(info))
        if m <= 0:
            sys.exit(f"cpu-clamp: PROC_PIDTHREADINFO on pid {pid} thread {handle} returned {m}")
        # proc_threadinfo: two uint64 times, then int32 cpu_usage, policy,
        # run_state, flags, sleep_time, curpri, priority, maxpriority.
        fields = struct.unpack_from("<2Q8i", info.raw)
        out.append((fields[8], fields[9]))
    return out


def answer(priorities: list[tuple[int, int]]) -> str:
    """`unclamped`, or `clamped:` and each clamped thread's base and ceiling."""
    clamped = [p for p in priorities if min(p) <= UTILITY_PRIORITY]
    if not clamped:
        return "unclamped"
    return "clamped: " + ", ".join(f"base {base} max {ceiling}" for base, ceiling in clamped)


def main() -> None:
    parser = argparse.ArgumentParser(description="Print whether a CPU clamp holds a process.")
    parser.add_argument("--pid", type=int, default=os.getpid(), help="the process to read (default: this one)")
    args = parser.parse_args()
    print(answer(thread_priorities(args.pid)) if sys.platform == "darwin" else "unclamped")


if __name__ == "__main__":
    main()
