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
        scenario = number % 12
        for index in range(3):
            (a / f"src{index}").write_text(f"{rng.random()}\n")
        empty = a / "empty"
        empty.touch()
        host(a, "add", ".")
        tree = host(a, "write-tree").strip().decode()
        shutil.copytree(a, b)
        args = ["apply", *rng.choice([[], ["--cached"], ["--index"], ["--check"]])]
        if number % 4 == 0:
            args.append("--unidiff-zero")
        strict_empty = False
        if scenario == 0:
            for src in sorted(a.glob("src*")):
                (a / ("z" + src.name)).write_bytes(src.read_bytes())
                src.write_text("edited\n")
            host(a, "add", "-A")
            patch = host(a, "diff", "--cached", "-C", tree)
        elif scenario <= 3:
            empty.write_text("filled\n")
            patch = host(a, "diff", *(["-R"] if scenario == 2 else []))
            args = ["apply"]
            if scenario == 2:
                args.append("-R")
            if scenario == 3:
                args.append("--unidiff-zero")
                strict_empty = True
            (b / "empty").write_text("peer\n")
        elif scenario < 6:
            def commit(message):
                host(a, "-c", "user.name=test", "-c", "user.email=t@example.invalid",
                     "commit", "-qam", message)
            commit("base")
            for i in range(2):
                (a / f"src{i}").write_text("change\n")
                commit(f"subject {i}\n\n+mail\n-trailer")
            patch = (host(a, "format-patch", "-2", "--stdout") if scenario == 4
                     else host(a, "log", "-p", "-2"))
        else:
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
        if scenario not in (1, 2, 3):
            for repo in (a, b):
                host(repo, "update-index", "--refresh")
        if scenario >= 6 and number % 3 == 0:
            if number % 2:
                patch = patch[:-rng.randint(1, min(8, len(patch)))]
            else:
                for repo in (a, b):
                    (repo / name).write_bytes(b"damaged\n")
        results = []
        for repo, command in ((a, [git]), (b, [binary, "git"])):
            # Git permits the zero-context prepend. This case requires refusal.
            if strict_empty and repo == a:
                results.append((1, [b"error: patch failed: empty:0"], snapshot(repo)))
                continue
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
