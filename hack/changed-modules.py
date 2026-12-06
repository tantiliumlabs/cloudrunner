#!/usr/bin/env python3
"""Print a GitHub Actions matrix of the Go modules to check.

    hack/changed-modules.py [BASE HEAD]

With BASE and HEAD, only modules with changed files are listed, unless a
change touches something every module depends on (go.work, pkg/, hack/,
CI workflows), in which case all are. Without them, all modules are listed.
Output: {"module": [...]} on stdout.
"""
import json
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
GLOBAL = ("go.work", "pkg/", "hack/", ".github/workflows/ci.yml")


def modules() -> list[str]:
    mods = []
    in_use = False
    for line in (ROOT / "go.work").read_text().splitlines():
        line = line.strip()
        if line.startswith("use ("):
            in_use = True
        elif in_use and line == ")":
            in_use = False
        elif in_use and line:
            mods.append(line.removeprefix("./"))
    return sorted(mods)


def main() -> None:
    mods = modules()
    if len(sys.argv) == 3:
        changed = subprocess.run(
            ["git", "-C", str(ROOT), "diff", "--name-only", f"{sys.argv[1]}...{sys.argv[2]}"],
            capture_output=True, text=True, check=True,
        ).stdout.split()
        if not any(f == g or f.startswith(g) for f in changed for g in GLOBAL):
            mods = [m for m in mods if any(f.startswith(m + "/") for f in changed)]
    print(json.dumps({"module": mods}))


if __name__ == "__main__":
    main()
