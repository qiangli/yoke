"""Interrupt actual writers twice and verify another commit can finish."""
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

binary = str(Path(sys.argv[1]).resolve())


def run(argv, cwd, env, check=True):
    return subprocess.run(argv, cwd=cwd, env=env, check=check,
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=60)


def check_writers(base):
    env = dict(os.environ, HOME=str(base), GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL='/dev/null',
               GIT_AUTHOR_NAME='a', GIT_COMMITTER_NAME='a', GIT_AUTHOR_EMAIL='a@b',
               GIT_COMMITTER_EMAIL='a@b', BASHY_HINTS='off')
    git = ['/usr/bin/git']
    native = [binary, 'git']
    seed = base/'seed'
    seed.mkdir()
    def seed_git(*args):
        run(git+list(args), seed, env)
    seed_git('init','-qb','main')
    (seed/'f').write_text('first\n')
    seed_git('add','f')
    seed_git('commit','-qm','first')
    seed_git('branch','base')
    (seed/'f').write_text('second\n')
    seed_git('commit','-qam','second')
    seed_git('tag','tag')
    seed_git('checkout','-qb','topic')
    (seed/'topic').write_bytes(b'topic change\n')
    seed_git('add','topic')
    seed_git('commit','-qm','topic')
    seed_git('checkout','-q','main')
    records=[]
    for name,args in [
        ('add',['add','f']), ('commit',['commit','-am','work']), ('amend',['commit','--amend','--no-edit']),
        ('checkout',['checkout','topic']), ('switch',['switch','topic']), ('reset',['reset','--hard','topic']),
        ('rm',['rm','-f','f']), ('clean',['clean','-fd']), ('merge',['merge','topic']),
        ('cherry-pick',['cherry-pick','topic']), ('revert',['revert','--no-edit','main']),
        ('stash',['stash','push','-u']), ('fetch',['fetch','.','topic:fetched']),
        ('push',['push','origin','topic']), ('pull',['pull','origin','topic']),
        ('worktree',['worktree','add','--detach','../linked','topic']), ('clone',['clone','.','../clone']),
        ('config',['config','test.item','value']), ('tag',['tag','-d','tag']), ('update-ref',['update-ref','refs/heads/new','topic'])
    ]:
        def fixture():
            temp=tempfile.TemporaryDirectory(dir=base)
            root=Path(temp.name)/'repo'
            shutil.copytree(seed,root)
            if name in ['add','commit','stash']:
                (root/'f').write_bytes(os.urandom(2*1024*1024))
            if name in ['stash','clean']:
                (root/'untracked').write_text('keep\n')
            if name in ['push','pull']:
                remote=root.parent/'remote.git'
                run(git+['clone','-q','--bare',str(seed),str(remote)],root,env)
                run(git+['remote','add','origin',str(remote)],root,env)
                if name=='push':run(git+['--git-dir='+str(remote),'update-ref','-d','refs/heads/topic'],root,env)
            return temp,root
        temp,root=fixture()
        with temp:
            started=time.monotonic()
            run(native+args,root,env)
            duration=time.monotonic()-started
        for sig,fraction in [(signal.SIGTERM,.5),(signal.SIGINT,.85)]:
            for attempt in range(4):
                temp,root=fixture()
                with temp:
                    with subprocess.Popen(native+args,cwd=root,env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL) as child:
                        time.sleep(min(duration,.2)*fraction*(.35**attempt))
                        child.send_signal(sig)
                        child.wait(timeout=30)
                        if child.returncode==0:continue
                        if child.returncode not in [-sig,128+sig]:raise RuntimeError((name,sig,child.returncode))
                    residue=[str(p.relative_to(root.parent)) for pat in ['*.lock','tmp_obj_*','tmp_idx_*','tmp_pack_*','.checkout-*','worktree-add-*'] for p in root.parent.rglob(pat)]
                    if residue:raise RuntimeError((name,sig,'left',residue))
                    run(native+['commit','--allow-empty','-qm','recovery'],root,env)
                    records.append((name,sig))
                    break
            else:raise RuntimeError((name,sig,'no interruption observed'))
    return records


if __name__=='__main__':
    with tempfile.TemporaryDirectory() as temp:
        records=check_writers(Path(temp))
    print(f'{len(records)} interruptions across {len(set(name for name,_ in records))} write forms; every recovery commit succeeded')
