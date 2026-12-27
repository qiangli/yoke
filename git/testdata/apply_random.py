"""Run with a Bashy executable, optional round count, and optional seed."""
import concurrent.futures
import os
from pathlib import Path
import random
import shutil
import subprocess
import sys
import tempfile

binary = os.path.abspath(sys.argv[1])
rounds = int(sys.argv[2]) if len(sys.argv) > 2 else 3000
seed = int(sys.argv[3]) if len(sys.argv) > 3 else 980
git = "/usr/bin/git"


def host(repo, *args, data=None):
    return subprocess.run([git, *args], cwd=repo, input=data,
                          check=True, stdout=subprocess.PIPE).stdout


def snapshot(repo):
    return (host(repo, "ls-files", "--stage"),
            {p.name: (p.read_bytes(), p.stat().st_mode) for p in repo.iterdir()
             if p.is_file()})


def trial(number):
    rng = random.Random(seed + number)
    with tempfile.TemporaryDirectory() as tmp:
        a, b = (Path(tmp) / name for name in ("a", "b"))
        a.mkdir()
        host(a, "init", "-q")
        name = rng.choice(["f", "my file", "café"])
        source = a / name
        lines = [f"{rng.randrange(10000)}\n".encode()
                 for _ in range(rng.randrange(2, 18))]
        if number % 8 == 0:
            lines[0] = b"\0" + rng.randbytes(35)
        source.write_bytes(b"".join(lines))
        host(a, "add", ".")
        tree = host(a, "write-tree").strip().decode()
        shutil.copytree(a, b)
        target = source
        if number % 7 in (0, 1):
            target = a / "new name"
            if number % 7 == 0:
                source.rename(target)
        if number % 7 != 1:
            i = rng.randrange(len(lines))
            lines[i:i + rng.randrange(2)] = [b"changed\n"]
        target.write_bytes(b"".join(lines))
        host(a, "add", "-A")
        patch = host(a, "diff", "--cached", "--binary", "-M", "-C",
                     "--find-copies-harder", f"-U{number % 4}", tree)
        shutil.rmtree(a)
        shutil.copytree(b, a)
        for repo in (a, b):
            host(repo, "update-index", "--refresh")
        if number % 3 == 0:
            if number % 2:
                patch = patch[:-rng.randint(1, min(8, len(patch)))]
            else:
                for repo in (a, b):
                    (repo / name).write_bytes(b"damaged\n")
        args = ["apply", *rng.choice([[], ["--cached"], ["--index"], ["--check"]])]
        if number % 4 == 0:
            args.append("--unidiff-zero")
        results = []
        for repo, command in ((a, [git]), (b, [binary, "git"])):
            p = subprocess.run(command + args, cwd=repo, input=patch,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                               env=dict(os.environ, BASHY_COORD_DIR=tmp+"/claims", BASHY_HINTS="off"))
            results.append((p.returncode, p.stderr.splitlines()[:1], snapshot(repo)))
        if results[0] != results[1]:
            return (number, args, results[0][:2], results[1][:2])


if __name__ == "__main__":
    print(f"seed={seed} rounds={rounds}", flush=True)
    with concurrent.futures.ThreadPoolExecutor(8) as pool:
        failures = [f for f in pool.map(trial, range(rounds)) if f]
    print("mismatches", len(failures), *failures[:30], sep="\n")
    sys.exit(bool(failures))
