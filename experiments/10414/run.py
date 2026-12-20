"""Reproduce #10414 from the root of the experiment branch, with Go overlays."""
import csv
import json
import os
from pathlib import Path
import re
import subprocess as sp
import sys
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PKG = Path("internal/gateway")
BASE = "55e49a754df76ef95546002a37c7299523dc0ca9"
GO = os.environ.get("LAB_GO", "go")
LINE = re.compile(r"LAB n=(-?\d+) delta=(\d+)/(\d+) bytes=(\d+) avg=\d+ opens=(\d+) idle=(\d+)")
CASES = {1, 3, 8, 32, 33, 40, -3, -8, -33}


def measure(tmp, variant):
    lab = "sibling_lab_test.go"
    files = {str(ROOT / PKG / lab): str(HERE / "testdata" / lab)}
    for name in ["codex_socket_keep_test.go", "codex_socket_keep.go"]:
        if variant == "base" and name == "codex_socket_keep.go":
            continue
        files[str(ROOT / PKG / name)] = str(tmp / PKG / name)
    overlay = tmp / "overlay.json"
    overlay.write_text(json.dumps({"Replace": files}), encoding="utf-8")
    exe = tmp / ("gateway.exe" if os.name == "nt" else "gateway.test")
    sp.run([GO, "test", "-tags", "nogui", "-c", f"-overlay={overlay}",
            "-o", str(exe), "./internal/gateway"], cwd=ROOT, check=True)
    pattern = "^Test(SiblingLab|CodexKeptSocketSibling.*|ResponsesThreadSampleKeepsItsOwnSocket)$"
    for run in range(1, 4):
        result = sp.run([str(exe), "-test.v", "-test.run", pattern, "-test.timeout", "120s"],
                        cwd=ROOT / PKG, capture_output=True, text=True, errors="replace", timeout=150)
        log = result.stdout + result.stderr
        failed = set(re.findall(r"^--- FAIL: (\S+)", log, re.M))
        expected = {"TestCodexKeptSocketSiblingThreads", "TestCodexKeptSocketSiblingIdentity"}
        want = expected if variant == "base" else set()
        passed = set(re.findall(r"^--- PASS: (\S+)", log, re.M))
        required = {"TestSiblingLab", "TestResponsesThreadSampleKeepsItsOwnSocket"} | (expected - want)
        matches = LINE.findall(log)
        if (result.returncode != int(bool(want)) or failed != want or not required <= passed
                or len(matches) != len(CASES) or {int(m[0]) for m in matches} != CASES):
            print(log, file=sys.stderr)
            raise RuntimeError(f"Unexpected test outcome for {variant} run {run}")
        for n, delta, turns, size, opens, idle in matches:
            n = int(n)
            if int(turns) != abs(n) * 3:
                raise RuntimeError("Incomplete follow-up count")
            yield variant, run, "parallel" if n < 0 else "round-robin", abs(n), delta, turns, size, opens, idle
        print(f"{variant} run {run}: 9 scenarios, expected regression outcomes", file=sys.stderr)


def main():
    sp.run(["git", "diff", "--quiet", BASE, "--", ".", ":(exclude)experiments/10414"],
           cwd=ROOT, check=True)
    with tempfile.TemporaryDirectory(prefix="lab10414-") as work:
        tmp = Path(work)
        (tmp / PKG).mkdir(parents=True)
        for name in ("codex_socket_keep_test.go", "codex_socket_keep.go"):
            src = sp.check_output(["git", "show", f"{BASE}:{PKG.as_posix()}/{name}"], cwd=ROOT)
            (tmp / PKG / name).write_bytes(src)
        for patch in ("author-tests.patch", "author-code.patch"):
            data = (HERE / "testdata" / patch).read_bytes().replace(b"\r\n", b"\n")
            sp.run(["git", "apply", "--no-index", "-"], input=data, cwd=tmp, check=True)
        rows = list(measure(tmp, "base")) + list(measure(tmp, "patch"))
    writer = csv.writer(sys.stdout, lineterminator="\n")
    writer.writerow("variant run schedule threads delta followups bytes opens idle".split())
    writer.writerows(rows)


if __name__ == "__main__":
    main()
