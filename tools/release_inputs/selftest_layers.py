"""Validate the optional station subset of a release catalogue. Never load scripts here."""
import re

STATION_SUITES = {
    'system': ['system'],
    'desktop': ['setup', 'login', 'desktop-basics', 'desktop', 'pinyin', 'applications',
                'appearance', 'sound', 'camera', 'video-site'],
    'power': ['aging'],
}
DESKTOP_CHECKS = ['PKG-05', 'SVC-01', 'SVC-02', 'USR-02', 'DSK-01', 'DSK-02', 'DSK-03', 'APP-01', 'APP-02']
LAYERS = ('delivery', 'kernel', 'io', 'system', 'media', 'desktop', 'power')


def validate_selection(selection, checks, ids, codes, batch):
    def require(ok):
        if not ok:
            raise ValueError('Invalid Debian station selection')

    def label(s):
        return isinstance(s, str) and 0 < len(s) <= 140 and s.isprintable() and s.strip() and '://' not in s

    def number(n):
        return type(n) is int and 0 < n < 10**15

    def pin(ref, target):
        require(isinstance(ref, dict) and set(ref) == {'id', 'code', 'target', 'sha256'}
                and all(isinstance(v, str) for v in ref.values()) and ref['target'] == target
                and re.fullmatch(r'[1-9][0-9]{0,14}', ref['id'])
                and re.fullmatch(r'[A-Za-z0-9_-]{1,100}', ref['code'])
                and re.fullmatch(r'[a-f0-9]{64}', ref['sha256'])
                and ref['id'] not in ids and ref['code'].lower() not in codes)
        ids.add(ref['id'])
        codes.add(ref['code'].lower())

    require(isinstance(selection, dict) and set(selection) == {'groups', 'layers', 'batch_titles', 'system', 'rounds'})
    rounds = selection['rounds']
    require(isinstance(rounds, dict) and set(rounds) == {'RBT-01', 'PWR-02', 'aging'}
            and type(rounds['aging']) is int and rounds['aging'] == 500
            and all(number(rounds[k]) and rounds[k] < rounds['aging'] for k in ('RBT-01', 'PWR-02')))
    groups, layers, titles = (selection[k] for k in ('groups', 'layers', 'batch_titles'))
    suites = {s for names in STATION_SUITES.values() for s in names} - {'video-site'} | {'smoke'}
    require(isinstance(groups, dict) and set(groups) == suites and all(number(v) for v in groups.values())
            and len(set(groups.values())) == len(groups))
    require(isinstance(titles, list) and len(titles) == 5 and all(label(t) for t in titles))
    require(isinstance(layers, list) and len(layers) == len(LAYERS))
    claimed = set(groups.values())
    pending = {k for k, c in checks.items() if c['mode'] == 'board'}
    short = {'kernel': ['SYS-08', 'SYS-09', 'SYS-11', *['TX-' + x['id'] for x in batch[6:]]],
             'media': ['TX-' + x['id'] for x in batch[3:6]]}
    for key, layer in zip(LAYERS, layers):
        fields = {'key', 'title'}
        if key in short:
            fields.add('daily')
        if key in STATION_SUITES:
            fields.add('station')
        if key not in ('delivery', 'power'):
            fields.update(('board', 'group_id'))
        require(isinstance(layer, dict) and set(layer) == fields and layer['key'] == key and label(layer['title'])
                and layer.get('station') == STATION_SUITES.get(key) and layer.get('daily') == short.get(key))
        if 'board' not in layer:
            continue
        require(number(layer['group_id']) and layer['group_id'] not in claimed)
        claimed.add(layer['group_id'])
        require(isinstance(layer['board'], list) and 1 <= len(layer['board']) <= 16)
        for row in layer['board']:
            require(isinstance(row, dict) and set(row) == {'check', 'ref'} and isinstance(row['check'], str)
                    and row['check'] in pending)
            pending.remove(row['check'])
            pin(row['ref'], 'board')
        if key == 'desktop':
            require([row['check'] for row in layer['board']] == DESKTOP_CHECKS)
    require(not pending and isinstance(selection['system'], list) and len(selection['system']) == 2)
    for item, target in zip(selection['system'], ('board', 'pc')):
        require(isinstance(item, dict) and set(item) == {'title', 'ref'} and label(item['title']))
        pin(item['ref'], target)
