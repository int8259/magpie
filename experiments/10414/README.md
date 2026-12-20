# Magpie #10414 · WebSocket reuse across Codex siblings

[Issue](https://github.com/yetone/magpie/issues/10414) · [Original fix by @haoshendong](https://github.com/haoshendong/magpie/commit/eb34bdc417f4da2ea66dfe596b4b69479396dc16) · [54 measurements](results.csv) · [Test harness](testdata/sibling_lab_test.go) · [Runner](run.py)

**Three siblings sharing one prompt cache key reduced mean follow-up payload from 33,599 to 510 bytes (98.5%) with the proposed fix in a fixed rotation.** The same workload also exposed a capacity limit. With 33 siblings rotating through 32 idle slots, the patched gateway lost every delta and opened a socket per request. With 33 concurrent siblings, 288 of 297 follow-ups still used deltas.

I would keep the sibling isolation change and evaluate eviction separately. These synthetic results alone do not establish how often a real session hits the limit or justify raising the pool cap.

## What changed

Windows amd64, Go 1.26.11. The baseline is [55e49a754](https://github.com/yetone/magpie/commit/55e49a754df76ef95546002a37c7299523dc0ca9), including #10357. Both variants run the [author's regression tests](testdata/author-tests.patch). Only the patched variant adds the [author's Go fix](testdata/author-code.patch), merged onto that baseline. The documentation conflict was excluded. The production files in this branch are unchanged.

The original gateway lost the first sibling's previous response ID on its second turn. Both sibling tests failed on the baseline and passed with the fix. The #10357 thread_sample regression passed on both. No delta referenced another sibling's response in this experiment.

## Results

| Schedule | Siblings | Delta follow-ups (main → patch, all runs) | Mean follow-up bytes (main → patch) | WS opens per run (main → patch) |
|---|---:|---:|---:|---:|
| Round robin | 1 | 9/9 → 9/9 | 510 → 510 | 1 → 1 |
| Round robin | 3 | 0/27 → 27/27 | 33,599 → 510 | 1 → 3 |
| Round robin | 8 | 0/72 → 72/72 | 33,599 → 510 | 1 → 8 |
| Round robin | 32 | 0/288 → 288/288 | 33,601 → 511 | 1 → 32 |
| Round robin | 33 | 0/297 → 0/297 | 33,601 → 33,601 | 1 → 132 |
| Round robin | 40 | 0/360 → 0/360 | 33,601 → 33,601 | 1 → 160 |
| Parallel | 3 | 4/27 → 27/27 | 28,697 → 510 | 9 → 3 |
| Parallel | 8 | 1/72 → 72/72 | 33,142 → 510 | 29 → 8 |
| Parallel | 33 | 1/297 → 288/297 | 33,489 → 1,514 | 129 → 36 |

The table uses the original results.csv. A [second 54-row run](recheck.csv) with the packaged runner reproduced every round-robin result and all patched delta counts. The baseline parallel hit counts varied, and the patched 33-way parallel payload totals differed by at most one byte per run depending on which sibling missed.

Each row pools three repetitions. Each sibling sends four turns, starting with a marker and 32 KiB of repeated ASCII text. Each follow-up carries the growing history to the gateway. The fake upstream checks the shared prompt cache key, item count and the exact previous response ID for each delta.

- **Round robin** sends A1, B1, C1, A2, B2, C2 and so on, waiting for each reply.
- **Parallel** starts one goroutine per sibling per round. The fake backend holds every reply until all requests in that round arrive. The next round waits for every reply.
- **Bytes** are the decoded upstream WebSocket message payloads for turns 2–4. The mean is the sum of bytes divided by the sum of follow-ups, rounded to whole bytes. Framing, TLS and compression on the wire are excluded.
- **Opens** counts all WebSocket handshakes across four turns, including the first. **Idle** in the CSV counts retained sockets after the last turn. Each CSV row is a scenario run, with three runs per variant and schedule/size pair.

The [pool](https://github.com/yetone/magpie/blob/55e49a754df76ef95546002a37c7299523dc0ca9/internal/gateway/codex_socket_keep.go#L191-L239) removes a socket while in use and keeps up to 32 idle sockets. In a fixed cycle of 33, every returned socket evicts the next one needed. With synchronized parallel requests, 32 sockets can be taken before the batch returns them. The limit applies to the whole pool. This experiment uses no competing sessions.

The gateway and fake upstream run locally. No live Codex, token-cache, memory, billing or end-to-end latency measurements were made. Concurrent baseline results can vary with scheduling.

## Reproduce

Use a fresh checkout of this experiment branch with Git, Python 3.10+ and Go 1.26.11 on PATH. Allow Go to download the project dependencies. Run the following in Bash or PowerShell.

~~~sh
git clone --single-branch --branch codex/experiment-10414 https://github.com/int8259/magpie.git magpie-10414
cd magpie-10414
python experiments/10414/run.py > rerun.csv
~~~

The runner checks the tracked source against the pinned baseline, applies the two patch files in a temporary directory, and compiles both variants using Go overlays. It checks the expected test outcomes and writes 54 measurements to stdout. Negative scenario numbers in the Go harness denote parallel execution. The CSV uses positive thread counts and a separate schedule column.
