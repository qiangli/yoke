"""Run native git conformance regressions against the supplied bashy executable."""
import concurrent.futures
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time
import unittest

B = [os.path.abspath(sys.argv.pop(1)), 'git']
G = ['/usr/bin/git']


class Conformance(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.env = dict(os.environ, HOME=temp.name, GIT_CONFIG_NOSYSTEM='1',
                        GIT_AUTHOR_NAME='test', GIT_AUTHOR_EMAIL='a@test',
                        GIT_COMMITTER_NAME='test', GIT_COMMITTER_EMAIL='a@test')
        self.git('init', '-qb', 'main')
        self.git('commit', '-qm', 'base', '--allow-empty')

    def invoke(self, program, *args):
        return subprocess.run(program + list(args), cwd=self.root, env=self.env,
                              capture_output=True, text=True, timeout=45)

    def git(self, *args):
        p = self.invoke(G, *args)
        self.assertEqual(p.returncode, 0, p.stderr)
        return p.stdout.strip()

    def simultaneous(self, commands):
        gate = threading.Barrier(len(commands))
        def start(command):
            gate.wait()
            return self.invoke(*command)
        with concurrent.futures.ThreadPoolExecutor(len(commands)) as pool:
            return list(pool.map(start, commands))

    def test_config(self):
        path = self.root / '.git/config'
        original = path.read_bytes()
        lock = path.with_suffix('.lock')
        lock.write_text('held')
        p = self.invoke(B, 'config', 'test.held', '1')
        self.assertEqual((p.returncode, path.read_bytes(), lock.read_text()),
                         (255, original, 'held'))
        lock.unlink()
        keys = ['test.writer%d' % i for i in range(40)]
        results = self.simultaneous([(B, 'config', k, 'ok') for k in keys])
        for k, p in zip(keys, results):
            if p.returncode == 0:
                self.assertEqual(self.git('config', k), 'ok')
            else:
                self.assertEqual(p.returncode, 255)
                self.assertTrue(p.stderr)

    def test_hook_index(self):
        (self.root/'sub').mkdir()
        (self.root/'sub/f').write_text('tracked')
        (self.root/'keep').write_text('keep')
        self.git('add','sub/f','keep')
        self.git('commit','-qm','tracked')
        hook = self.root/'.git/hooks/pre-commit'
        hook.write_text("""#!/bin/sh
set -eu
cd sub
b() { "$G13_PROGRAM" git "$@"; }
test "$GIT_INDEX_FILE" = .git/index
test "$(b write-tree)" = "$(/usr/bin/git write-tree)"
test "$(b ls-files)" = "$(/usr/bin/git ls-files)"
echo changed >f
b add f
test "$(b diff --cached --name-only)" = "$(/usr/bin/git diff --cached --name-only)"
test "$(b status --porcelain)" = "$(/usr/bin/git status --porcelain)"
b reset HEAD -- f
test "$(b write-tree)" = "$(/usr/bin/git rev-parse 'HEAD^{tree}')"
b read-tree HEAD
b add f
""")
        hook.chmod(0o755)
        self.env['G13_PROGRAM'] = B[0]
        self.git('commit','--allow-empty','-qm','hook')
        self.assertEqual(self.git('show','HEAD:sub/f'),'changed')
        self.assertEqual(self.git('show','HEAD:keep'),'keep')

    def test_push(self):
        base = self.git('rev-parse', 'HEAD')
        self.git('branch', 'left')
        for name in ['left', 'right']:
            self.git('checkout', '-qB', name, base)
            self.git('commit', '--allow-empty', '-qm', name)
        self.git('init', '--bare', '-q', 'remote')
        self.git('push', '-q', 'remote', base + ':refs/heads/main')
        for peer in [B, G]:
            for i in range(12):
                with self.subTest(peer=peer, round=i):
                    self.git('--git-dir=remote', 'update-ref', 'refs/heads/main', base)
                    results = self.simultaneous([(prog, 'push', 'remote', name + ':main')
                                                 for prog, name in [(B, 'left'), (peer, 'right')]])
                    winners = [name for name, p in zip(['left','right'], results) if p.returncode == 0]
                    self.assertEqual(len(winners), 1, [p.stderr for p in results])
                    self.assertEqual(self.git('--git-dir=remote','rev-parse','main'), self.git('rev-parse',winners[0]))

    def test_head_lock(self):
        self.git('checkout','-qb','side')
        (self.root/'f').write_text('side')
        self.git('add','f')
        self.git('commit','-qm','side')
        base = self.git('rev-parse','main')
        for args in [('commit','--allow-empty','-m','held'), ('merge','--ff-only','side'), ('reset','--hard','side')]:
            self.git('checkout','-q','main')
            self.git('reset','--hard',base)
            lock = self.root/'.git/HEAD.lock'
            lock.write_text('held')
            result = self.invoke(B,*args)
            lock.unlink()
            with self.subTest(cmd=args):
                self.assertNotEqual(result.returncode,0)
                self.assertEqual(self.git('rev-parse','HEAD'),base)
                self.assertFalse((self.root/'f').exists())

    def test_forms(self):
        (self.root/'sub').mkdir()
        (self.root/'f').write_text('file')
        self.git('add','f')
        self.git('remote','add','origin','.')
        self.git('tag','v2')
        self.git('tag','v10')
        self.git('config','url.https://example.invalid/.insteadOf','short:')
        for args in [('ls-remote','--refs','.'),('ls-remote','--sort=-refname','.'),
                     ('ls-remote','--get-url','origin'), ('ls-remote','--get-url','short:test'),
                     ('ls-remote','--sort','-v:refname','.'),('diff','--cached','--name-status'),
                     ('-C','sub','rev-parse','--show-cdup'),('rev-parse','--symbolic-full-name','HEAD'),
                     ('rev-parse','--path-format=absolute','--git-dir'),('rev-parse',':0:f'),
                     ('-C','sub','rev-parse','--path-format=relative','--show-toplevel'),
                     ('-C','.git','rev-parse','--git-dir')]:
            with self.subTest(cmd=args):
                actual = self.invoke(B,*args)
                expected = self.invoke(G,*args)
                self.assertEqual((actual.returncode,actual.stdout),(expected.returncode,expected.stdout))

    def test_read_tree(self):
        (self.root/'f').write_text('file')
        self.git('add','f')
        tree = self.git('write-tree')
        for flags in [('-m',),('--reset','-u')]:
            self.git('reset','--hard','HEAD')
            with self.subTest(flags=flags):
                self.assertEqual(self.invoke(B,'read-tree',*flags,tree).returncode,0)
                self.assertEqual(self.git('write-tree'),tree)
                if '-u' in flags: self.assertEqual((self.root/'f').read_text(),'file')

    def test_read_tree_dirty(self):
        f = self.root/'f'
        f.write_text('original')
        self.git('add','f')
        tree = self.git('write-tree')
        f.write_text('staged')
        self.git('add','f')
        before = self.git('write-tree')
        f.write_text('unstaged')
        p = self.invoke(B,'read-tree','-m',tree)
        self.assertNotEqual(p.returncode,0)
        self.assertEqual(self.git('write-tree'),before)
        self.assertEqual(f.read_text(),'unstaged')

    def test_interrupt(self):
        for i in range(1400):
            (self.root/str(i)).write_text('content')
        self.git('add','.')
        self.git('commit','-qm','files')
        with subprocess.Popen(B+['worktree','add','--detach','linked'],cwd=self.root,
                              env=self.env,stdout=subprocess.PIPE,stderr=subprocess.PIPE) as p:
            while not list((self.root/'.git').glob('worktree-add-*')) and p.poll() is None:
                time.sleep(.001)
            p.terminate()
            p.communicate(timeout=20)
            self.assertNotEqual(p.returncode,0)
        self.assertFalse(list((self.root/'.git').glob('worktree-add-*')))

    def test_include(self):
        (self.root/'alias').symlink_to(self.root, target_is_directory=True)
        (self.root/'author').write_text('[user]\n name = Included\n email = included@test\n')
        (self.root/'.gitconfig').write_text('[includeIf "gitdir:'+str(self.root/'alias')+'/"]\n path = '+str(self.root/'author')+'\n')
        for key in ['GIT_AUTHOR_NAME','GIT_AUTHOR_EMAIL','GIT_COMMITTER_NAME','GIT_COMMITTER_EMAIL']:
            del self.env[key]
        self.env['PWD'] = str(self.root/'alias')
        for program in [G,B]:
            p = self.invoke(program,'-C',str(self.root/'alias'),'commit','--allow-empty','-m','author')
            self.assertEqual(p.returncode,0,p.stderr)
            self.assertEqual(self.git('log','-1','--format=%an'),'Included')

    def test_receive_rules(self):
        self.git('init', '-q', '--bare', 'remote')
        self.git('push','remote','main')
        self.git('commit','--allow-empty','-qm','second')
        self.git('--git-dir=remote','config','receive.denyNonFastForwards','true')
        self.assertEqual(self.invoke(B,'push','remote','main').returncode, 0)
        self.git('branch','old','HEAD^')
        forced = self.invoke(B,'push','--force','remote','old:main')
        self.git('--git-dir=remote','config','receive.denyDeletes','true')
        deleted = self.invoke(B,'push','remote',':refs/heads/main')
        self.assertNotEqual(forced.returncode, 0)
        self.assertNotEqual(deleted.returncode, 0)
        self.assertEqual(self.git('--git-dir=remote','rev-parse','main'), self.git('rev-parse','main'))

    def test_packed(self):
        self.git('branch', 'victim')
        self.git('pack-refs', '--all')
        lock = self.root / '.git/packed-refs.lock'
        lock.write_text('held')
        self.assertNotEqual(self.invoke(B, 'branch', '-D', 'victim').returncode, 0)
        self.assertEqual(self.git('rev-parse', 'victim'), self.git('rev-parse','HEAD'))
        lock.unlink()
        delete, pack = self.simultaneous([(B,'branch','-D','victim'), (G,'pack-refs','--all')])
        self.assertEqual(self.invoke(G,'show-ref','--verify','refs/heads/victim').returncode == 0,
                         delete.returncode != 0)
        self.git('fsck','--no-dangling')


if __name__ == '__main__':
    unittest.main()
