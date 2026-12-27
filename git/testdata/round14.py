"""Focused CLI comparisons. Pass the absolute path to bashy."""
import os
import signal
import subprocess
import sys
import time
import shutil
import tempfile
import unittest
from pathlib import Path

BASHY = os.path.abspath(sys.argv.pop(1))


class Round14(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)/"repo"
        self.root.mkdir()
        self.env = dict(os.environ, HOME=self.tmp.name, GIT_CONFIG_GLOBAL=str(self.root/'global'),
                        GIT_CONFIG_NOSYSTEM='1', GIT_AUTHOR_NAME='a', GIT_AUTHOR_EMAIL='a@b',
                        GIT_COMMITTER_NAME='a', GIT_COMMITTER_EMAIL='a@b')
        self.git('init', '-qb', 'main')
        (self.root/'f').write_text('base\n')
        self.git('add', 'f')
        self.git('commit', '-qm', 'base')

    def git(self, *args):
        return subprocess.check_output(['/usr/bin/git', *args], cwd=self.root, env=self.env).strip()

    def bashy(self, *args):
        return subprocess.run([BASHY, 'git', *args], cwd=self.root, env=self.env, capture_output=True)

    def test_nested(self):
        self.git('worktree', 'add', '--detach', 'linked')
        (self.root/'linked/precious').write_text('owned')
        self.bashy('stash', '-u')
        self.assertTrue((self.root/'linked/precious').exists())

    def test_nested_replaces_tracked_directory(self):
        for kind in ['clone','linked']:
            for args in [('stash','-u'),('clean','-ffd'),('add','-A'),
                         ('checkout','HEAD','--','d'),('reset','--hard','HEAD'),('rm','-rf','d')]:
                with self.subTest(kind=kind,args=args):
                    child=self.root/'d'
                    child.mkdir()
                    (child/'f').write_text('tracked')
                    self.git('add','d')
                    self.git('commit','-qm','outer')
                    shutil.rmtree(child)
                    if kind=='clone':
                        self.git('clone','-q','.','d')
                    else:
                        self.git('worktree','add','-q','--detach','d')
                    (child/'f').write_text('precious')
                    (child/'untracked').write_text('owned')
                    self.bashy(*args)
                    self.assertEqual((child/'f').read_text(),'precious')
                    self.assertEqual((child/'untracked').read_text(),'owned')
                    if kind=='linked':
                        self.git('worktree','remove','--force','d')
                    else:
                        shutil.rmtree(child)
                    self.git('reset','-q','--hard','HEAD^')

    def test_gitlinks(self):
        self.git('worktree','add','--detach','linked')
        self.git('clone','-q','.','nested')
        self.assertEqual(self.bashy('add','-A').returncode,0)
        for name in ['linked','nested']:
            want=b'160000 '+self.git('rev-parse','HEAD')+b' 0\t'+name.encode()
            self.assertEqual(self.git('ls-files','--stage','--',name),want)

    def test_tip(self):
        self.git('commit', '--allow-empty', '-qm', 'other')
        other = self.git('rev-parse', 'HEAD')
        self.git('reset', '--hard', 'HEAD^')
        os.mkfifo(self.root/'message')
        base=self.git('rev-parse','HEAD')
        for _ in range(10):
            self.git('update-ref','HEAD',base)
            with subprocess.Popen([BASHY,'git','commit','--allow-empty','-F','message'],
                                  cwd=self.root, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as p:
                with (self.root/'message').open('w') as stream:
                    self.git('update-ref', 'HEAD', other)
                    stream.write('slow\n')
                p.communicate(timeout=15)
                self.assertNotEqual(p.returncode, 0)
                self.assertEqual(self.git('rev-parse','HEAD'), other)

    def test_two_writers(self):
        for i in range(10):
            self.git('read-tree','HEAD')
            children=[]
            for label in ['left','right']:
                name=f'{label}-{i}'
                index=self.root/'.git'/('index-'+label)
                shutil.copyfile(self.root/'.git/index',index)
                env=dict(self.env,GIT_INDEX_FILE=str(index))
                cmd=[BASHY,'git','commit','--allow-empty','-qm',name]
                children.append((subprocess.Popen(cmd,cwd=self.root,env=env,stdout=subprocess.PIPE,stderr=subprocess.PIPE),cmd,env))
            for child,_,_ in children:
                child.communicate(timeout=20)
            for child,cmd,env in children:
                if child.returncode:
                    subprocess.run(cmd,cwd=self.root,env=env,check=True,capture_output=True)
            history=self.git('log','--format=%s','-2').splitlines()
            self.assertEqual(set(history),{f'left-{i}'.encode(),f'right-{i}'.encode()})

    def test_diff_details(self):
        self.git('branch','other')
        self.git('mv','f','renamed')
        (self.root/'blob').write_bytes(b'a\x00b')
        self.git('add','blob')
        self.git('commit','-qm','details')
        for args in [['other...main'],['--stat','other...main'],['--shortstat','other...main'],['--numstat','other...main'],['--name-status','other...main'],['--name-only','other...main'],['--quiet','other...main'],['--exit-code','other...main']]:
            with self.subTest(args=args):
                want=subprocess.run(['/usr/bin/git','diff',*args],cwd=self.root,env=self.env,capture_output=True)
                got=self.bashy('diff',*args)
                self.assertEqual((got.returncode,got.stdout),(want.returncode,want.stdout))
        (self.root/'renamed').chmod(0o755)
        self.assertEqual(self.bashy('diff','HEAD').stdout.strip(),self.git('diff','HEAD'))

    def test_interrupt(self):
        for sig in [signal.SIGTERM, signal.SIGINT]:
            with self.subTest(sig=sig):
                (self.root/'f').write_bytes(os.urandom(16*1024*1024))
                with subprocess.Popen([BASHY,'git','commit','-am','slow'], cwd=self.root,
                                      env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as p:
                    deadline=time.monotonic()+15
                    while not (self.root/'.git/logs/HEAD.lock').exists():
                        if p.poll() is not None or time.monotonic()>deadline:
                            self.fail('did not observe HEAD log lock')
                        time.sleep(.001)
                    p.send_signal(sig)
                    p.communicate(timeout=15)
                self.assertFalse(list((self.root/'.git').rglob('*.lock')))
                self.assertEqual(self.bashy('commit','--allow-empty','-m','next').returncode,0)

    def test_interrupted_object(self):
        (self.root/'f').write_bytes(os.urandom(16*1024*1024))
        for sig in [signal.SIGTERM,signal.SIGINT]:
            with subprocess.Popen([BASHY,'git','add','f'],cwd=self.root,env=self.env,stdout=subprocess.PIPE,stderr=subprocess.PIPE) as child:
                deadline=time.monotonic()+12
                pack=self.root/'.git/objects/pack'
                while not list(pack.glob('tmp_obj_*')):
                    if child.poll() is not None or time.monotonic()>deadline:self.fail('did not observe temporary blob')
                    time.sleep(.001)
                child.send_signal(sig);child.communicate(timeout=15)
            self.assertFalse(list(pack.glob('tmp_obj_*')))
            self.assertEqual(self.bashy('commit','--allow-empty','-qm','recovery').returncode,0)

    def test_diff(self):
        (self.root/'f').write_text('modified')
        for args in [['HEAD'],['HEAD','--','f'],['--color=never','HEAD'],['--shortstat'],['--numstat'],['-U1'],['-w']]:
            with self.subTest(args=args):
                result=self.bashy('diff',*args)
                self.assertEqual(result.returncode,0)
                self.assertEqual(result.stdout.strip(),self.git('diff',*args))

    def test_whitespace_context_and_raw_bytes(self):
        for old,new in [(b'old\xff\n',b'old\xfe\n'),(b'a\t 1\nbb\n',b'a1\nbbb\n')]:
            (self.root/'f').write_bytes(old)
            self.git('commit','-qam','old')
            (self.root/'f').write_bytes(new)
            args=['diff','-w','--exit-code','HEAD']
            got=self.bashy(*args)
            want=subprocess.run(['/usr/bin/git',*args],cwd=self.root,env=self.env,capture_output=True)
            self.assertEqual((got.returncode,got.stdout),(want.returncode,want.stdout))

    def test_whitespace_only_rename(self):
        (self.root/'f').write_text('one\ntwo\nthree\nfour\n')
        self.git('commit','-qam','before')
        self.git('mv','f','g')
        (self.root/'g').write_text('one  \ntwo\nthree\nfour\n')
        self.git('commit','-qam','after')
        args=['diff','-w','HEAD^...HEAD']
        want=subprocess.check_output(['/usr/bin/git',*args],cwd=self.root,env=self.env)
        self.assertEqual(self.bashy(*args).stdout,want)

    def test_diff_matrix(self):
        (self.root/'a').write_text('a\nb\nc\n')
        (self.root/'z').write_bytes(b'base\0x')
        self.git('add','.')
        self.git('commit','-qm','before')
        self.git('branch','before')
        self.git('mv','a','new')
        (self.root/'new').write_text('a\nb\nc\nlast')
        (self.root/'z').write_bytes(b'\0updated')
        (self.root/'f').write_text(' base  \n')
        (self.root/'f').chmod(0o755)
        for phase, comparisons in [('worktree',[[],['HEAD'],['HEAD','--','new']]),
                                   ('index',[['--cached']]), ('commit',[['before...HEAD']])]:
            if phase=='index':
                self.git('add','-A')
            if phase=='commit':
                self.git('commit','-qm','after')
            for revs in comparisons:
                for flag in ['', '--shortstat','--numstat','--stat','-w','-U1','--name-status',
                             '--name-only','--color=never','--quiet','--exit-code']:
                    args=['diff']+([flag] if flag else [])+revs
                    with self.subTest(phase=phase,args=args):
                        want=subprocess.run(['/usr/bin/git',*args],cwd=self.root,env=self.env,capture_output=True)
                        got=self.bashy(*args)
                        self.assertEqual((got.returncode,got.stdout),(want.returncode,want.stdout))

    def test_quoted_rename_stats(self):
        self.git('mv','f','m\tü')
        self.git('commit','-qm','rename')
        for flag in ['--stat','--numstat']:
            args=['diff',flag,'HEAD^...HEAD']
            want=subprocess.check_output(['/usr/bin/git',*args],cwd=self.root,env=self.env)
            self.assertEqual(self.bashy(*args).stdout,want)

    def test_modified_rename(self):
        (self.root/'f').write_text(''.join(f'line {i}\n' for i in range(20)))
        self.git('commit','-qam','lines'); self.git('branch','before')
        self.git('mv','f','new')
        with (self.root/'new').open('a') as stream:stream.write('extra\n')
        self.git('commit','-qam','edited rename')
        for flag in [[],['--stat'],['--numstat'],['--name-status'],['--name-only'],['--shortstat']]:
            with self.subTest(flag=flag):
                args=['diff',*flag,'before...HEAD']
                got=self.bashy(*args)
                self.assertEqual(got.returncode,0)
                self.assertEqual(got.stdout.strip(),self.git(*args))

    def test_config(self):
        self.git('config','include.path','absent')
        self.assertEqual(self.bashy('status','--porcelain').returncode,0)
        (self.root/'.git/absent').write_text('[test]\n value = included\n')
        self.assertEqual(self.bashy('config','test.value').stdout,b'included\n')
        self.git('config','extensions.worktreeConfig','true')
        self.assertEqual(self.bashy('log','-1').returncode,0)

    def test_fetch(self):
        self.git('branch','old')
        self.git('commit','--allow-empty','-qm','new')
        self.assertEqual(self.bashy('fetch','.','old:main').returncode,128)
        self.git('branch','target')
        self.assertEqual(self.bashy('fetch','.','old:target').returncode,1)

    def test_hook(self):
        hook = self.root/'.git/hooks/post-checkout'
        hook.write_text('#!/bin/sh\ntouch ran\n')
        hook.chmod(0o755)
        result = self.bashy('switch','-c','other')
        self.assertTrue(result.returncode or (self.root/'ran').exists())

    def test_clone_hook(self):
        templates=self.root/'templates'
        hook=templates/'hooks/post-checkout'
        hook.parent.mkdir(parents=True)
        hook.write_text('#!/bin/sh\ntouch hook-ran\n')
        hook.chmod(0o755)
        self.env['GIT_TEMPLATE_DIR']=str(templates)
        got=self.bashy('clone','.','new')
        self.assertTrue(got.returncode or (self.root/'new/hook-ran').exists())
        if got.returncode:
            self.assertFalse((self.root/'new').exists())

    def test_target_hook(self):
        self.git('switch','-qc','withhook')
        hook=self.root/'hooks/post-checkout'
        hook.parent.mkdir()
        hook.write_text('#!/bin/sh\ntouch hook-ran\n')
        hook.chmod(0o755)
        self.git('add','hooks');self.git('commit','-qm','hook')
        self.git('switch','-q','main')
        self.git('config','core.hooksPath','hooks')
        for args in [['switch','withhook'],['worktree','add','new','withhook']]:
            with self.subTest(args=args):
                result=self.bashy(*args)
                marker=self.root/('new' if args[0]=='worktree' else '.')/'hook-ran'
                self.assertTrue(result.returncode or marker.exists())
                self.assertEqual(self.git('symbolic-ref','--short','HEAD'),b'main')

    def test_key(self):
        original = (self.root/'.git/config').read_bytes()
        for key in ['k.1x','k.x_y']:
            self.assertNotEqual(self.bashy('config',key,'bad').returncode,0)
            self.assertEqual((self.root/'.git/config').read_bytes(),original)

    def test_global_tree(self):
        self.git('config','--global','core.worktree','../elsewhere')
        (self.root/'mine').touch()
        self.bashy('clean','-fd')
        self.assertTrue((self.root/'mine').exists())

    def test_config_edit(self):
        cfg=self.root/'global'
        cfg.write_text('# keep this\n[test]\n  keep = exactly # here\n  value = before\n')
        self.assertEqual(self.bashy('config','--global','test.value','a\nb').returncode,0)
        self.assertEqual(self.git('config','--global','test.value'),b'a\nb')
        self.assertTrue(cfg.read_bytes().startswith(b'# keep this\n[test]\n  keep = exactly # here\n'))
        self.assertNotIn(b'bare',cfg.read_bytes())

    def test_receive(self):
        self.git('clone','-q','--bare','.','remote')
        self.git('commit','--allow-empty','-qm','new')
        self.git('push','-q','remote','main')
        tip=self.git('--git-dir=remote','rev-parse','main')
        self.git('reset','--hard','HEAD^')
        self.git('config','--global','receive.denyNonFastForwards','true')
        self.assertNotEqual(self.bashy('push','--force','remote','main').returncode,0)
        self.assertEqual(self.git('--git-dir=remote','rev-parse','main'),tip)

    def test_receive_include(self):
        self.git('clone','-q','--bare','.','remote')
        self.git('commit','--allow-empty','-qm','new')
        self.git('push','-q','remote','main')
        tip=self.git('--git-dir=remote','rev-parse','main')
        self.git('reset','--hard','HEAD^')
        (self.root/'receive-policy').write_text('[receive]\n denyNonFastForwards = true\n')
        self.git('config','--global','include.path',str(self.root/'receive-policy'))
        self.assertNotEqual(self.bashy('push','--force','remote','main').returncode,0)
        self.assertEqual(self.git('--git-dir=remote','rev-parse','main'),tip)

    def test_receive_log(self):
        self.git('clone','-q','--bare','.','remote')
        self.git('--git-dir=remote','config','core.logAllRefUpdates','true')
        self.git('commit','--allow-empty','-qm','new')
        self.assertEqual(self.bashy('push','remote','main').returncode,0)
        self.assertEqual(self.git('--git-dir=remote','reflog','-1','--format=%gs','main'),b'push')

    def test_reflog_reads(self):
        self.git('commit','--allow-empty','-qm','next')
        for args in [['reflog','show','main'],['rev-parse','HEAD@{1}'],['log','-g']]:
            with self.subTest(args=args):
                result=self.bashy(*args)
                self.assertEqual(result.returncode,0)
                self.assertEqual(result.stdout.strip(),self.git(*args))

    def test_worktree_logs(self):
        self.assertEqual(self.bashy('worktree','add','-b','topic','linked').returncode,0)
        self.assertEqual(self.git('reflog','-1','--format=%gs','topic'),b'branch: Created from HEAD')
        self.assertEqual(self.git('-C','linked','reflog','-1','--format=%gs'),b'reset: moving to HEAD')

    def test_push_log(self):
        self.git('clone','-q','--bare','.','remote')
        self.git('remote','add','origin','remote')
        self.git('fetch','-q','origin')
        self.git('commit','--allow-empty','-qm','next')
        self.assertEqual(self.bashy('push','origin','main').returncode,0)
        self.assertEqual(self.git('reflog','-1','--format=%gs','origin/main'),b'update by push')

    def test_agent_forms(self):
        for args in [['symbolic-ref','--short','HEAD'],['rev-parse','--git-path','index']]:
            self.assertEqual(self.bashy(*args).stdout.strip(),self.git(*args))
        self.assertEqual(self.bashy('worktree','add','--detach','linked').returncode,0)
        self.assertEqual(self.git('-C','linked','rev-parse','HEAD'),self.git('rev-parse','HEAD'))

    def test_tags(self):
        self.git('tag','exists')
        result = self.bashy('tag','-d','exists','missing')
        self.assertEqual(result.returncode,1)
        self.assertEqual(self.git('tag'),b'')

    def test_stash(self):
        (self.root/'f').write_text('changes')
        self.assertEqual(self.bashy('stash','push','-qm','msg').returncode,0)
        self.assertEqual(self.bashy('reflog','-3').stdout.strip(),self.git('reflog','-3'))
        (self.root/'f').write_text('changes')
        (self.root/'.git/HEAD.lock').touch()
        self.assertNotEqual(self.bashy('stash','push').returncode,0)


if __name__ == '__main__':
    unittest.main()
