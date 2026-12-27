# src/metrics/

The always-on metrics store: VictoriaMetrics, run by the platform's service
manager (the `service-victoriametrics` entry of `src/metrics/requirements.json`,
rendered per `src/services/AGENTS.md`), scraping the daemon, the
store and the sidecar every 15 seconds and keeping 30 days. The plan is
`docs/archive/PLAN-runtime-metrics.md`; the calls made building it are
`docs/decisions/METRICS-JUDGEMENT-CALLS.md`. How to query it, add a metric, and when to
offer one: the `zettel-metrics` skill (`skills/zettel-metrics/`).

Its program is Homebrew's `victoria-metrics` on macOS and, on Linux, the
publisher's release pinned by sha256 in `src/metrics/requirements.json`
(`install.release`), installed into `~/.local/bin`. A new version is a new pin
for both machines, in one change.

- `scrape.yml` is the scrape config, copied by `tools/install/requirements.sh` into
  `$ZETTEL_HOME/metrics/scrape.yml`. Its only targets are the files
  each runtime advertises under `$ZETTEL_HOME/metrics/targets/`
  (`zettel/logging/metrics`): no runtime has a fixed port.
- `store.json` names the store's import endpoint and the scrape job, copied
  beside `scrape.yml`. Every runtime pushes its final values there when its
  surface closes, so what it recorded after its last scrape is kept (an
  outgoing daemon's handover transfers, judgement call 13). Its port and job
  must match the service entry's `-httpListenAddr` and `scrape.yml`'s `job_name`;
  `src/daemon/reposcans` fails when they drift.
- `requirements.json` installs VictoriaMetrics (Homebrew) and the service.
- The store answers PromQL on `127.0.0.1:8428`. No test starts it: tests read
  a runtime's `/metrics` directly.

## Its memory: two caches are capped, the total is not

VictoriaMetrics sizes its caches from the machine's memory: 60% of it, 31 GB on
a 48 GB Mac. Two of them grow with the queries of a burst, so the service entry
caps each with its own flag (`src/metrics/requirements.json`):

- `-storage.cacheSizeIndexDBDataBlocks=512MB`: the index blocks a query reads
  to find its series. Uncapped, a burst of 30-day queries took it to 1.3 GB.
- `-storage.cacheSizeStorageMetricName=256MB`: the names of the series a query
  answered. Uncapped it stood at 800 MB on the live store.

Measured 2026-12-23 on copies of the store (3.1 GB, 30 days, about 600,000
series a day), the same queries on each:

| | default | capped |
| --- | --- | --- |
| Footprint after three 30- and 14-day queries, each run twice | 2.6 GB | 1.7 GB |
| Peak, with a 30-day latency per version after them | 5.3 GB | 4.0 GB |
| Restart p90 over 30 days, first run | 11.5 s | 11.2 s |
| Spend per workspace over 30 days, first run | 10.7 s | 12.0 s |
| Every latency's p50 over 14 days, first run | 13.2 s | 13.6 s |
| `vendor_first_output` per version over 30 days, first run | 3.2 s | 3.5 s |
| Any of the first three again | under 0.9 s | under 0.9 s |

- NEVER CAP THE TOTAL (`-memory.allowedBytes`, `-memory.allowedPercent`). The
  same number is the allowance for running queries, a quarter of it for all of
  them together. A 30-day latency per version is estimated at up to 5.5 GB
  (`vendor_update_gap`, 441,000 series), which the default allows. At 1 GB total
  the store refused `page_boot` over 30 days, and other 30-day queries ran out
  of their 30 seconds.
- Ingestion needs neither cache. A merge gate's test samples are found through
  the series ID cache, which held 135 MB with 314,000 series.
- `src/daemon/reposcans` holds the entry to both rules.
- A service already installed takes a changed flag at its next install, since
  no deploy restarts the metrics store:
  `tools/install/requirements.sh install --only service-victoriametrics`.

## Where each series comes from

- The test runner (`tools/test/runner/internal/testtimes`), pushed through
  `storeimport` when a merge queue gate's run ends:
  `zettel_test_seconds{suite, test, outcome, trigger}` and
  `zettel_test_suite_seconds{suite, outcome, trigger}`, and every unit's
  `zettel_test_unit_{wall_seconds,cpu_seconds,max_rss_bytes,block_reads,block_writes}{suite, unit, outcome, trigger}`.
  Only a gate pushes:
  the daemon names the root and trigger in the gate's environment, and the
  runner removes both before any unit starts.

- Every Go runtime (`zettel/logging/metrics`): the Go runtime collector
  and `zettel_build_info{program, build}`.
- The daemon only: `zettel_deployed_version_info{version}`
  (`src/daemon/internal/runtimemetrics`).
- The Resource Manager only (program `resources`,
  `src/services/resources`): `zettel_process_*{process, workspace, tool}`,
  `zettel_host_*` and the restart windows' series
  (`src/shared/procmetrics`), read from the kernel at scrape time.
