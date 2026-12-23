#!/usr/bin/env python3
"""Give each checked-out file a date made from its content (#292).

Go's test cache keys a result on the size and date of every file the test
reads. A CI checkout dates all files "now", so no result was ever reused
between two runs. With this, the same content has the same date in every
checkout, and changed content a different one, so a changed file always makes
its tests run again. Run it in CI before the tests, never on your own copy:
editors and make go by the dates.

    python3 scripts/stable-mtimes.py
"""
import os
import subprocess

BASE = 1_000_000_000  # 2001: Go doesn't cache results that read very new files


def main() -> None:
    out = subprocess.run(["git", "ls-files", "-sz"], check=True, capture_output=True).stdout
    dirs = {"."}
    for entry in filter(None, out.split(b"\0")):
        meta, path = entry.split(b"\t", 1)
        mode, blob, _ = meta.split()
        name = os.fsdecode(path)
        parent = os.path.dirname(name)
        while parent and parent not in dirs:
            dirs.add(parent)
            parent = os.path.dirname(parent)
        if mode not in (b"100644", b"100755") or not os.path.isfile(name):
            continue  # a link or a submodule keeps its date: its tests just run
        seconds = BASE + int(blob[:7], 16)
        ns = seconds * 1_000_000_000 + int(blob[7:14], 16)
        os.utime(name, ns=(ns, ns))
    # A folder's date changes with the files in it; Go keys on their names too.
    for d in dirs:
        os.utime(d, (BASE, BASE))


if __name__ == "__main__":
    main()
