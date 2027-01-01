#!/usr/bin/env python3
"""Write progress.json, what the Progress screen shows, from the repository's own history.

    python3 make_progress.py --releases RELEASES --out FILE [--repo DIR] [--ref origin/main]

RELEASES is the repository's list of releases as GitHub's API gives it, one JSON object on a line:

    gh api --paginate 'repos/OWNER/NAME/releases?per_page=100' \
      --jq '.[] | select(.draft | not) | {tag_name, published_at}' > RELEASES

Everything else is read from git. The repository is public and so is every number here. The file holds
no name and no address of a person.
"""
import argparse
import collections
import datetime
import json
import re
import subprocess
import sys
import zoneinfo

SCHEMA = 'witself.progress.v1'
# The time zone whose days are counted, so that the same history always gives the same days.
ZONE = zoneinfo.ZoneInfo('America/Denver')
PARTS_DAYS = 30
LATEST = 12
# The longest title, in characters.
TITLE = 76

# Files whose size says nothing about the work: written by a tool, pictures, or recorded test data.
GENERATED = re.compile(
    r'(^|/)(package-lock\.json|go\.sum|THIRD_PARTY[^/]*)$'
    r'|\.(svg|png|jpe?g|ico|pdf|json|golden|snap)$'
    r'|(^|/)testdata/|(^|/)[^/]*-scratch/')

# The part of the product a path belongs to: the first prefix that fits.
PARTS = (
    ('internal/localcell/', 'Local Cell'),
    ('internal/', 'Core product'),
    ('cmd/', 'Core product'),
    ('apps/', 'iPhone and iPad apps'),
    ('docs/', 'Documents'),
    ('web/', 'Website'),
    ('infra/', 'Hosting'),
    ('charts/', 'Hosting'),
    ('regions/', 'Hosting'),
    ('images/', 'Hosting'),
    ('packaging/', 'Hosting'),
    ('scripts/', 'Checks and releases'),
    ('tools/', 'Checks and releases'),
    ('.github/', 'Checks and releases'),
    ('Makefile', 'Checks and releases'),
)
OTHER = 'Everything else'

Change = collections.namedtuple('Change', 'at subject files')


def part_of(path):
    return next((name for prefix, name in PARTS if path.startswith(prefix)), OTHER)


def title_of(subject):
    """A change's first line as a short title: without its number, its area and its explanation.

    What is cut off a long one is marked: a title never claims to be the whole when it is not.
    """
    text = re.sub(r'\s*\(#\d+\)\s*$', '', subject.strip())
    # "(slice LC-S6B)", "(ROOTS1, ROOTS2)": our own names for pieces of work say nothing to a reader.
    text = re.sub(r'\s*\((?:slice |batch )?[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*\d*(?:, [^()]*)?\)\s*$', '', text)
    # "apps/apple: a Hub screen ..." and "feat(store)!: add ...": the area in front goes.
    text = re.sub(r'^[\w./,()! -]{1,60}?:\s+', '', text, count=1)
    for end in (' — ', ' – ', '; '):
        text = text.split(end, 1)[0]
    text = text.rstrip(' .,:')
    if len(text) > TITLE:
        # Two lines on a phone: up to a comma near the end of them, or else a word.
        room = text[:TITLE]
        comma = room.rfind(', ')
        text = (room[:comma] if comma >= TITLE // 2 else room.rsplit(' ', 1)[0]).rstrip(' .,:(') + '…'
    return text[:1].upper() + text[1:]


def parse_log(text):
    """The changes in the output of `git log --numstat --format=%x01%ct%x02%s`, newest first."""
    changes = []
    for block in text.split('\x01')[1:]:
        head, _, body = block.partition('\n')
        at, _, subject = head.partition('\x02')
        files = []
        for line in body.splitlines():
            if line.count('\t') < 2:
                continue
            added, deleted, path = line.split('\t', 2)
            # git prints "-" for both numbers of a binary file.
            lines = 0 if added == '-' else int(added) + int(deleted)
            files.append((path, lines))
        changes.append(Change(int(at), subject, files))
    return changes


def parse_releases(text):
    found = []
    for line in text.splitlines():
        if line.strip():
            one = json.loads(line)
            moment = datetime.datetime.fromisoformat(one['published_at'].replace('Z', '+00:00'))
            found.append((int(moment.timestamp()), one['tag_name']))
    return sorted(found, reverse=True)


def day_of(at):
    return datetime.datetime.fromtimestamp(at, ZONE).date()


def stamp(at):
    return datetime.datetime.fromtimestamp(at, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def size_of(change):
    return sum(lines for path, lines in change.files if not GENERATED.search(path))


def main_part(change):
    """The part that holds most of a change's lines; of parts alike, the one named first above."""
    weight = collections.Counter()
    for path, lines in change.files:
        weight[part_of(path)] += 1 + (0 if GENERATED.search(path) else lines)
    order = [name for _, name in PARTS] + [OTHER]
    return min(weight, key=lambda name: (-weight[name], order.index(name)), default=OTHER)


def build(changes, releases, now):
    """The document. `changes` and `releases` are newest first, `now` is in seconds."""
    if not changes:
        raise ValueError('the history holds no change')
    today = day_of(now)
    days = collections.defaultdict(lambda: [0, 0])
    parts = collections.Counter()
    for change in changes:
        day = day_of(change.at)
        days[day][0] += 1
        days[day][1] += size_of(change)
        if day > today - datetime.timedelta(days=PARTS_DAYS):
            parts.update({part_of(path) for path, _ in change.files})
    shipped = collections.Counter(day_of(at) for at, _ in releases)
    news = [{'at': stamp(c.at), 'kind': 'change', 'title': title_of(c.subject), 'part': main_part(c)}
            for c in changes[:LATEST]]
    news += [{'at': stamp(at), 'kind': 'release', 'title': f"Version {tag.removeprefix('v')} released"}
             for at, tag in releases[:LATEST]]
    news.sort(key=lambda one: one['at'], reverse=True)
    return {
        'schema': SCHEMA,
        'generated_at': stamp(now),
        'through': today.isoformat(),
        'changes': len(changes),
        'releases': len(releases),
        'days': [{'day': day.isoformat(), 'changes': n, 'lines': lines}
                 for day, (n, lines) in sorted(days.items())],
        'release_days': [{'day': day.isoformat(), 'releases': n} for day, n in sorted(shipped.items())],
        'parts_days': PARTS_DAYS,
        'parts': [{'name': name, 'changes': n}
                  for name, n in sorted(parts.items(), key=lambda one: (-one[1], one[0])) if name != OTHER],
        'latest': news[:LATEST],
    }


def text_of(document):
    """JSON with one line for each day and each entry: small, and a change of it can be read."""
    lines = []
    for key, value in document.items():
        if isinstance(value, list):
            rows = ',\n'.join('    ' + json.dumps(one, ensure_ascii=False) for one in value)
            lines.append(f'  {json.dumps(key)}: [\n{rows}\n  ]' if value else f'  {json.dumps(key)}: []')
        else:
            lines.append(f'  {json.dumps(key)}: {json.dumps(value, ensure_ascii=False)}')
    return '{\n' + ',\n'.join(lines) + '\n}\n'


def main(arguments):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--repo', default='.')
    parser.add_argument('--ref', default='origin/main')
    parser.add_argument('--releases', required=True)
    parser.add_argument('--out', required=True)
    parser.add_argument('--now', type=int, help='seconds since 1970, for a repeatable file')
    given = parser.parse_args(arguments)
    # A shallow clone would quietly count too little.
    shallow = subprocess.run(['git', '-C', given.repo, 'rev-parse', '--is-shallow-repository'],
                             check=True, capture_output=True, text=True).stdout.strip()
    if shallow != 'false':
        raise SystemExit('make_progress: the clone is shallow; fetch the whole history first')
    log = subprocess.run(['git', '-C', given.repo, '-c', 'core.quotePath=false', 'log', '--no-renames', '--numstat',
                          '--format=%x01%ct%x02%s', given.ref, '--'],
                         check=True, capture_output=True, text=True, encoding='utf-8', errors='replace').stdout
    with open(given.releases, encoding='utf-8') as file:
        releases = parse_releases(file.read())
    now = given.now if given.now is not None else int(datetime.datetime.now(datetime.timezone.utc).timestamp())
    document = build(parse_log(log), releases, now)
    with open(given.out, 'w', encoding='utf-8', newline='\n') as file:
        file.write(text_of(document))
    print(f"make_progress: {document['changes']} changes, {document['releases']} releases, "
          f"{len(document['days'])} days with work, through {document['through']}")


if __name__ == '__main__':
    main(sys.argv[1:])
