"""Run apply --index beside 100 independent git add commands."""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import os
import subprocess
import sys
import tempfile
import threading
import time

binary = os.path.abspath(sys.argv[1])
git = "/usr/bin/git"
with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)
    def host(*args):
        return subprocess.check_output([git, *args], cwd=root)
    host("init", "-q")
    names = [f"file-{n}" for n in range(300)]
    peers = [f"peer-{n}" for n in range(100)]
    for name in names:
        (root / name).write_text("old\n")
    host("add", ".")
    for name in names:
        (root / name).write_text("new\n")
    patch = host("diff")
    host("checkout", "--", ".")
    for name in peers:
        (root / name).write_text(name)
    start = threading.Barrier(2)

    def run(command, data=None):
        deadline = time.monotonic() + 90
        while True:
            p = subprocess.run(command, input=data, cwd=root, capture_output=True,
                               env=dict(os.environ, BASHY_COORD_DIR=tmp+"/.git/claims", BASHY_HINTS="off"))
            if p.returncode == 0:
                return
            if b"lock" not in p.stderr or time.monotonic() >= deadline:
                raise RuntimeError(p.stderr)
            time.sleep(.01)

    def apply():
        start.wait()
        run([binary, "git", "apply", "--index"], patch)

    with ThreadPoolExecutor(1) as pool:
        applying = pool.submit(apply)
        start.wait()
        for name in peers:
            run([git, "add", name])
        applying.result()
    assert set(host("ls-files").decode().splitlines()) == set(peers + names)
    assert host("diff", "--name-only") == b""
    assert all((root / n).read_text() == "new\n" for n in names)
    print("300 patched, 100 peer adds retained")
