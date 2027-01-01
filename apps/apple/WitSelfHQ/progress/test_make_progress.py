"""Tests of make_progress.py. Run from this folder: python3 -B -m unittest"""
import datetime
import json
import os
import subprocess
import tempfile
import unittest

import make_progress as progress


def at(text):
    return int(datetime.datetime.fromisoformat(text).timestamp())


def change(when, subject='area: a change (#1)', *files):
    return progress.Change(at(when), subject, list(files) or [('internal/store/a.go', 10)])


class Titles(unittest.TestCase):
    def test_short_titles(self):
        for subject, title in {
            'apps/apple: a Hub screen that shows what the account runs on, a local or a managed hub (#1325)':
                'A Hub screen that shows what the account runs on, a local or a managed hub',
            'deps: combine the December module, action and Worker updates (#1)':
                'Combine the December module, action and Worker updates',
            'store: seven fixes for sign-up, account recovery, realm deletion and AI-tool connections (batch FIX7)':
                'Seven fixes for sign-up, account recovery…',
            'localcell: join their children (slice LC-S6B) (#861)': 'Join their children',
            'localcell: shorten test paths (ROOTS1, ROOTS2)': 'Shorten test paths',
            'docs: explain backups (and restores)': 'Explain backups (and restores)',
            'ci: the iOS fast lane — a change to the app alone gets its own check (#1319)': 'The iOS fast lane',
            'ci, release: run the Local Cell package\'s tests in four parts (#1321)':
                'Run the Local Cell package\'s tests in four parts',
            'feat(store)!: add portable narrative memory': 'Add portable narrative memory',
            'Initial Witself design-doc set': 'Initial Witself design-doc set',
            'apps/apple: an Account screen; a beta may come from an earlier commit': 'An Account screen',
            'fix: keep "a: b" as it is.': 'Keep "a: b" as it is',
        }.items():
            self.assertEqual(progress.title_of(subject), title)

    def test_a_long_title_ends_at_a_word(self):
        title = progress.title_of('docs: ' + 'word ' * 60)
        self.assertTrue(title.endswith('word…'), title)
        self.assertLessEqual(len(title), progress.TITLE + 1)


class Parts(unittest.TestCase):
    def test_parts(self):
        for path, part in {
            'internal/localcell/trust/a.go': 'Local Cell',
            'internal/localcellular.go': 'Core product',
            'cmd/witself/main.go': 'Core product',
            'apps/x/README.md': 'iPhone and iPad apps',
            '.github/workflows/ci.yml': 'Checks and releases',
            'README.md': progress.OTHER,
        }.items():
            self.assertEqual(progress.part_of(path), part, path)

    def test_the_main_part_holds_most_lines(self):
        one = change('2026-12-30T12:00:00+00:00', 'x', ('docs/a.md', 5), ('web/b.js', 90), ('docs/c.png', 4000))
        self.assertEqual(progress.main_part(one), 'Website')
        self.assertEqual(progress.main_part(change('2026-12-30T12:00:00+00:00')._replace(files=[])), progress.OTHER)


class Documents(unittest.TestCase):
    now = at('2027-01-01T22:45:00+00:00')

    def test_days_sizes_and_parts(self):
        document = progress.build([
            # 23:30 on December 31 in the project's time zone, the next day in UTC.
            change('2027-01-01T06:30:00+00:00', 'a: late', ('internal/a.go', 7), ('go.sum', 900)),
            change('2026-12-31T20:00:00+00:00', 'a: noon', ('internal/b.go', 3), ('docs/b.md', 2)),
            # The 30 days up to January 1 begin on December 3.
            change('2026-12-03T20:00:00+00:00', 'a: first', ('web/c.js', 1)),
            change('2026-12-02T20:00:00+00:00', 'a: before', ('infra/c.js', 1)),
        ], [(at('2027-01-01T14:59:52+00:00'), 'v0.0.348')], self.now)
        self.assertEqual(document['through'], '2027-01-01')
        self.assertEqual(document['changes'], 4)
        self.assertEqual(document['days'][-1], {'day': '2026-12-31', 'changes': 2, 'lines': 12})
        self.assertEqual(document['release_days'], [{'day': '2027-01-01', 'releases': 1}])
        self.assertEqual(document['parts'], [
            {'name': 'Core product', 'changes': 2},
            {'name': 'Documents', 'changes': 1},
            {'name': 'Website', 'changes': 1},
        ])

    def test_the_latest_are_changes_and_releases_in_one_order(self):
        changes = [change(f'2026-12-{day:02}T12:00:00+00:00', f'a: change {day}') for day in range(30, 10, -1)]
        document = progress.build(changes, [(at('2026-12-29T18:00:00+00:00'), 'v1.2.3')], self.now)
        self.assertEqual(len(document['latest']), progress.LATEST)
        self.assertEqual([one['title'] for one in document['latest'][:3]],
                         ['Change 30', 'Version 1.2.3 released', 'Change 29'])
        self.assertNotIn('part', document['latest'][1])

    def test_an_empty_history_is_refused(self):
        with self.assertRaises(ValueError):
            progress.build([], [], self.now)


class FromGit(unittest.TestCase):
    """The whole script on a small repository of its own."""

    def git(self, *arguments, when=None):
        environment = {'PATH': os.environ['PATH'], 'HOME': self.folder, 'GIT_CONFIG_NOSYSTEM': '1',
                       'GIT_AUTHOR_NAME': 'Somebody', 'GIT_AUTHOR_EMAIL': 'somebody@example.com',
                       'GIT_COMMITTER_NAME': 'Somebody', 'GIT_COMMITTER_EMAIL': 'somebody@example.com'}
        if when:
            environment |= {'GIT_AUTHOR_DATE': when, 'GIT_COMMITTER_DATE': when}
        subprocess.run(['git', '-C', self.repo, *arguments], check=True, capture_output=True, env=environment)

    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.folder = holder.name
        self.repo = os.path.join(self.folder, 'repo')
        os.mkdir(self.repo)
        self.git('init', '-q', '-b', 'main')
        for name, when in (('one', '2026-12-30T12:00:00Z'), ('zwei ü', '2026-12-31T12:00:00Z')):
            os.makedirs(os.path.join(self.repo, 'docs'), exist_ok=True)
            with open(os.path.join(self.repo, 'docs', name + '.md'), 'w', encoding='utf-8') as file:
                file.write('a\nb\nc\n')
            self.git('add', '-A')
            self.git('commit', '-q', '-m', f'docs: add {name}', when=when)
        self.releases = os.path.join(self.folder, 'releases')
        with open(self.releases, 'w', encoding='utf-8') as file:
            file.write('{"tag_name":"v0.1.0","published_at":"2026-12-31T13:00:00Z"}\n')
        self.out = os.path.join(self.folder, 'progress.json')

    def run_script(self, repo):
        progress.main(['--repo', repo, '--ref', 'main', '--releases', self.releases, '--out', self.out,
                       '--now', str(at('2027-01-01T12:00:00+00:00'))])

    def test_the_file(self):
        self.run_script(self.repo)
        with open(self.out, encoding='utf-8') as file:
            text = file.read()
        document = json.loads(text)
        self.assertEqual(document['schema'], progress.SCHEMA)
        self.assertEqual([one['lines'] for one in document['days']], [3, 3])
        self.assertEqual([one['title'] for one in document['latest']],
                         ['Version 0.1.0 released', 'Add zwei ü', 'Add one'])
        # Public, but it is about the work, not about who did it.
        self.assertNotIn('omebody', text)

    def test_a_shallow_clone_is_refused(self):
        self.git('clone', '-q', '--depth', '1', 'file://' + self.repo, os.path.join(self.folder, 'shallow'))
        with self.assertRaises(SystemExit):
            self.run_script(os.path.join(self.folder, 'shallow'))


if __name__ == '__main__':
    unittest.main()
