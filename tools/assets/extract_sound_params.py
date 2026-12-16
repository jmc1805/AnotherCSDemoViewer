#!/usr/bin/env python3
"""Extract CS2's real sound-audibility parameters from the game's own VPK.

Same contract as `tools/assets/extract_map_calibration.mjs`, for the same reason: the
numbers in `static/sound.logic.js` are supposed to be transcriptions of Valve's
data, not estimates, so there has to be a way to re-derive them. This tool
decompiles the shipped soundevent files, reads each event's
`distance_volume_mapping_curve`, and diffs the resulting audible distances
against `SoundLogic.RADII`. It exits non-zero on a mismatch.

    python tools/assets/extract_sound_params.py            # table + diff
    python tools/assets/extract_sound_params.py --all      # every event, not just the
                                                    # ones the viewer models

A soundevent is audible out to the distance at which its curve reaches zero:
`soundstacks_csgo_mega.vsndstck` compares the curve's output against
`voice_culling_threshold` and culls the voice below it, so the curve's zero
crossing is a real cutoff and not a fade that trails off forever. Loud events
are authored as TWO events - a near layer and a `*Distant` child - so the
ceiling for those is the child's last keyframe, not the parent's zero.

Needs Source2Viewer-CLI and a CS2 install; both are read from the same two
settings the map-zone extractor uses (`data/analysis_data/cs2_game_dir` and
`.../source2viewer_cli`), overridable with $CS2_GAME_DIR / $SOURCE2VIEWER_CLI.
Developer tooling: the shipped app never runs this.
"""
from __future__ import annotations

import argparse
import os
import re
import shutil
import subprocess
import sys
import tempfile

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

# The events the 2D viewer's audibility layer actually models, and the
# SoundLogic.RADII key each one backs. `None` means "no matching key yet".
MODELLED = [
    # label                     file          near event              distant child
    ('footstep (running)',      'footsteps',  'Base.Footstep',        None,                       'footstep'),
    ('landing',                 'footsteps',  'Base.Land',            None,                       None),
    ('gunshot (unsuppressed)',  'weapons',    'Weapon_AK47.Single',   'Weapon_AK47.SingleDistant', 'gunshot'),
    ('gunshot (suppressed)',    'weapons',    'Weapon_USP.SilencedShot', None,                    'gunshot_sil'),
    ('gunshot (MP5-SD)',        'weapons',    'Weapon_MP5.Single',    None,                       'gunshot_sil'),
    ('HE detonation',           'weapons',    'BaseGrenade.Explode',  'BaseGrenade.ExplodeDistant', 'explosion'),
    ('flashbang detonation',    'weapons',    'Flashbang.Explode',    'Flashbang.ExplodeDistant', 'explosion'),
    ('molotov ignition',        'weapons',    'Molotov.Start',        'Molotov.StartDistant',     'fire_ignite'),
    ('fire burn loop',          'weapons',    'Inferno.Loop',         None,                       'fire_loop'),
    ('grenade bounce',          'weapons',    'HEGrenade.Bounce',     None,                       None),
    ('bomb plant',              'weapons',    'c4.plant',             None,                       'bomb_plant'),
    ('bomb defuse (start)',     'weapons',    'c4.disarmstart',       None,                       'bomb_defuse'),
    ('C4 beep',                 'weapons',    'C4.10Seconds',         None,                       None),
    ('reload / handling',       'weapons',    'Weapon_AK47.Clipin',   None,                       None),
]

FILES = {
    'weapons': 'soundevents/game_sounds_weapons.vsndevts',
    'footsteps': 'soundevents/game_sounds_footsteps.vsndevts',
    'player': 'soundevents/game_sounds_player.vsndevts',
}


# --------------------------------------------------------------------------
# KV3 text parsing. The soundevent dumps are plain `key = value` blocks; we
# need scalars, nested blocks and arrays (curves are arrays of number arrays).
# --------------------------------------------------------------------------
_TOKEN = re.compile(r'"(?:[^"\\]|\\.)*"|[\[\]{}=,]|[^\s\[\]{}=,]+')


class _Parser:
    def __init__(self, text: str) -> None:
        self.t = _TOKEN.findall(re.sub(r'<!--.*?-->', '', text, flags=re.S))
        self.i = 0

    def _peek(self):
        return self.t[self.i] if self.i < len(self.t) else None

    def _next(self):
        tok = self.t[self.i]
        self.i += 1
        return tok

    def value(self):
        tok = self._next()
        if tok == '{':
            return self.block()
        if tok == '[':
            return self.array()
        if tok.startswith('"'):
            return tok[1:-1]
        if tok in ('true', 'false'):
            return tok == 'true'
        try:
            return float(tok)
        except ValueError:
            return tok

    def array(self):
        out = []
        while True:
            tok = self._peek()
            if tok is None or tok == ']':
                self._next()
                return out
            if tok == ',':
                self._next()
                continue
            out.append(self.value())

    def block(self):
        out = {}
        while True:
            tok = self._peek()
            if tok is None or tok == '}':
                self._next()
                return out
            if tok == ',':
                self._next()
                continue
            key = self._next().strip('"')
            if self._next() != '=':
                raise ValueError(f'expected = after {key}')
            out[key] = self.value()


def parse_kv3(path: str) -> dict:
    with open(path, encoding='utf-8', errors='replace') as fh:
        p = _Parser(fh.read())
    if p._next() != '{':
        raise ValueError(f'{path}: not a KV3 block')
    return p.block()


# --------------------------------------------------------------------------
# Curve reading
# --------------------------------------------------------------------------
def curve(event: dict) -> list[tuple[float, float]]:
    """[(distance, volume)] from an event's distance_volume_mapping_curve."""
    rows = event.get('distance_volume_mapping_curve')
    if not isinstance(rows, list):
        return []
    return [(float(r[0]), float(r[1])) for r in rows
            if isinstance(r, list) and len(r) >= 2]


def cutoff(event: dict) -> float | None:
    """Distance at which this event stops being heard.

    The zero crossing AFTER the curve has been loud - a `*Distant` layer opens
    with a 0.0 keyframe as its fade-IN, which is not a cutoff. If the curve
    never returns to zero (Valve simply stopped authoring it), the last
    keyframe is the horizon.
    """
    pts = curve(event)
    if not pts:
        return None
    peaked = False
    for dist, vol in pts:
        if vol > 0.001:
            peaked = True
        elif peaked:
            return dist
    return pts[-1][0]


# --------------------------------------------------------------------------
# Extraction
# --------------------------------------------------------------------------
def _setting(name: str, env: str) -> str:
    if os.environ.get(env):
        return os.environ[env]
    path = os.path.join(REPO, 'data', 'analysis_data', name)
    if os.path.isfile(path):
        with open(path, encoding='utf-8') as fh:
            return fh.read().strip()
    return ''


def extract(dest: str) -> dict[str, dict]:
    game = _setting('cs2_game_dir', 'CS2_GAME_DIR')
    cli = _setting('source2viewer_cli', 'SOURCE2VIEWER_CLI')
    if not game or not os.path.isdir(game):
        sys.exit('no CS2 install: set $CS2_GAME_DIR or data/analysis_data/cs2_game_dir')
    if not cli or not os.path.isfile(cli):
        sys.exit('no Source2Viewer-CLI: set $SOURCE2VIEWER_CLI or '
                 'data/analysis_data/source2viewer_cli')
    vpk = os.path.join(game, 'game', 'csgo', 'pak01_dir.vpk')
    if not os.path.isfile(vpk):
        sys.exit(f'not found: {vpk}')

    subprocess.run([cli, '-i', vpk, '-o', dest, '-d',
                    '-f', 'soundevents/game_sounds_'],
                   check=True, stdout=subprocess.DEVNULL)

    out = {}
    for key, rel in FILES.items():
        path = os.path.join(dest, *rel.split('/'))
        if not os.path.isfile(path):
            sys.exit(f'extractor produced no {rel}')
        out[key] = parse_kv3(path)
    return out


# --------------------------------------------------------------------------
# Diff against static/sound.logic.js
# --------------------------------------------------------------------------
def code_radii() -> dict[str, float]:
    """RADII as the shipped viewer currently has them, read as TEXT.

    Same trick the map-zone extractor uses on MAP_LIBRARY: the file always
    ships with the app, and reading it as text avoids a second copy of the
    table living in this tool.
    """
    path = os.path.join(REPO, 'static', 'sound.logic.js')
    with open(path, encoding='utf-8') as fh:
        src = fh.read()
    block = re.search(r'const RADII = \{(.*?)\};', src, re.S)
    if not block:
        sys.exit('could not find `const RADII = {...}` in static/sound.logic.js')
    return {m.group(1): float(m.group(2))
            for m in re.finditer(r'(\w+)\s*:\s*(\d+)', block.group(1))}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--all', action='store_true',
                    help='print every soundevent, not just the modelled ones')
    ap.add_argument('--keep', metavar='DIR',
                    help='extract into DIR and keep it (default: a temp dir)')
    args = ap.parse_args()

    dest = args.keep or tempfile.mkdtemp(prefix='cs2snd-')
    try:
        data = extract(dest)
    finally:
        if not args.keep:
            shutil.rmtree(dest, ignore_errors=True)

    if args.all:
        for fkey, events in sorted(data.items()):
            print(f'===== {fkey}')
            for name, ev in sorted(events.items()):
                if not isinstance(ev, dict):
                    continue
                pts = curve(ev)
                if not pts:
                    continue
                tail = ' '.join(f'{d:.0f}:{v:.2f}' for d, v in pts)
                print(f'  {name:46s} cutoff={cutoff(ev):8.0f}  {tail}')
            print()
        return 0

    radii = code_radii()
    print(f'{"sound":26s} {"near":>8s} {"distant":>8s} {"audible":>8s}   '
          f'{"RADII key":12s} {"in code":>8s}')
    print('-' * 86)
    problems = []
    for label, fkey, near_name, far_name, radii_key in MODELLED:
        events = data[fkey]
        near = events.get(near_name)
        if near is None:
            problems.append(f'{label}: event {near_name} is gone from the VPK')
            continue
        near_cut = cutoff(near)
        far_cut = cutoff(events[far_name]) if far_name and far_name in events else None
        audible = max(x for x in (near_cut, far_cut) if x is not None)
        have = radii.get(radii_key) if radii_key else None
        flag = ''
        # Exact against the rounded measurement. A tolerance here would be a
        # licence to nudge, which is the whole thing this tool exists to stop:
        # the code carries whole units, so it must carry round(measured) and
        # not a tidier number nearby.
        if have is not None and have != round(audible):
            flag = '  <-- differs'
            problems.append(
                f'{label}: RADII.{radii_key} = {have:.0f} but the game says '
                f'{round(audible)} (curve ends at {audible:.2f})')
        print(f'{label:26s} {near_cut:8.0f} '
              f'{"" if far_cut is None else f"{far_cut:8.0f}"!s:>8s} {audible:8.0f}   '
              f'{radii_key or "-":12s} {"-" if have is None else f"{have:.0f}":>8s}{flag}')

    unchecked = set(radii) - {k for *_, k in MODELLED if k}
    if unchecked:
        print(f'\nRADII keys this tool does not check: {", ".join(sorted(unchecked))}')

    if problems:
        print('\n%d mismatch(es):' % len(problems))
        for p in problems:
            print(f'  - {p}')
        return 1
    print('\nstatic/sound.logic.js agrees with the game files.')
    return 0


if __name__ == '__main__':
    sys.exit(main())
