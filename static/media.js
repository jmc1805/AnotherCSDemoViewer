/**
 * media.js - the Media page (templates/media.html): recorded in-game clips
 * and the original demo files.
 *
 *   Recorded Clips - GET /clips/recorded, POST /clips/recorded/delete
 *                    (internal/webserver/clipfiles.go)
 *   Demo Files     - GET /demos/files, POST /demos/files/delete,
 *                    POST /demos/files/keep (internal/webserver/demofiles.go)
 */
// ── Recorded clips ──────────────────────────────────────────────────────
// GET /clips/recorded lists every .mp4 under the clips folder (plus the
// _frames folders a failed recording leaves); POST /clips/recorded/delete
// removes them. Videos are unloaded before a delete - a <video> still
// streaming a file is what keeps Windows from removing it.
const rcList    = document.getElementById('rc-list');
const rcSummary = document.getElementById('rc-summary');
const rcFrames  = document.getElementById('rc-frames');
const rcAll     = document.getElementById('rc-all');
let rcData = null;
const rcOpen = new Set();   // match_ids expanded - kept across a re-list after a delete

const rcEsc = s => String(s == null ? '' : s).replace(/[&<>"']/g,
    c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
function rcSize(n) {
    if (n >= 1e9) return (n / 1e9).toFixed(2) + ' GB';
    if (n >= 1e6) return (n / 1e6).toFixed(1) + ' MB';
    if (n >= 1e3) return Math.round(n / 1e3) + ' KB';
    return n + ' B';
}
const rcSum = (arr, k) => arr.reduce((t, x) => t + (x[k] || 0), 0);

function rcRender(d) {
    rcData = d;
    const groups = d.matches || [];
    const nClips = groups.reduce((t, g) => t + g.clips.length, 0);
    const leftovers = groups.flatMap(g => g.leftovers.map(l => ({ match_id: g.match_id, file: l.dir, bytes: l.bytes })));
    const clipBytes = groups.reduce((t, g) => t + rcSum(g.clips, 'bytes'), 0);
    const frameBytes = rcSum(leftovers, 'bytes');

    rcSummary.textContent = nClips
        ? nClips + ' clip' + (nClips === 1 ? '' : 's') + ' · ' + rcSize(clipBytes)
        : 'No recorded clips';
    rcAll.hidden = !nClips;
    rcFrames.hidden = !leftovers.length;
    rcFrames.textContent = 'Delete leftover frames (' + rcSize(frameBytes) + ')';
    rcFrames.title = leftovers.length + ' frame folder(s) left behind by recordings that did not finish';

    if (!nClips) {
        rcList.innerHTML = leftovers.length ? '' : '<p class="rc-empty">Nothing recorded yet.</p>';
        return;
    }
    rcList.innerHTML = groups.filter(g => g.clips.length).map((g, gi) => {
        const name = g.match
            ? '<a href="/match?match=' + encodeURIComponent(g.match) + '&tab=highlights">' + rcEsc(g.match_id) + '</a>'
            : rcEsc(g.match_id) + ' <span class="rc-gone">match deleted</span>';
        const rows = g.clips.map((c, ci) => {
            const label = c.name
                ? '<span class="rc-cname">' + rcEsc(c.name) + '</span> <span class="rc-cid">' + rcEsc(c.file) + '</span>'
                : '<span class="rc-cid">' + rcEsc(c.file) + '</span>';
            return '<tr data-g="' + gi + '" data-c="' + ci + '">'
                + '<td>' + label + '</td>'
                + '<td class="rc-num">' + (c.duration != null ? c.duration.toFixed(1) + ' s' : '–') + '</td>'
                + '<td class="rc-num">' + rcSize(c.bytes) + '</td>'
                + '<td class="rc-num rc-date">' + rcEsc(new Date(c.modified * 1000).toLocaleString()) + '</td>'
                + '<td class="rc-btns"><button type="button" class="cp-btn rc-play">▶ play</button>'
                + '<button type="button" class="cp-btn rc-danger rc-del" title="Delete this clip file">🗑</button></td>'
                + '</tr>';
        }).join('');
        return '<details class="rc-group" data-g="' + gi + '"' + (rcOpen.has(g.match_id) ? ' open' : '') + '>'
            + '<summary class="rc-ghead"><span class="rc-gname">' + name + '</span>'
            + '<span class="rc-gmeta">' + g.clips.length + ' clip' + (g.clips.length === 1 ? '' : 's')
            + ' · ' + rcSize(rcSum(g.clips, 'bytes')) + '</span>'
            + '<button type="button" class="cp-btn rc-danger rc-gdel">Delete all from this match</button></summary>'
            + '<table class="rc-table">' + rows + '</table></details>';
    }).join('');
}

function rcLoad() {
    rcSummary.textContent = 'Loading…';
    fetch('/clips/recorded').then(r => r.json()).then(d => {
        if (!d.ok) throw new Error(d.error || 'Could not list clips.');
        rcRender(d);
    }).catch(e => {
        rcSummary.innerHTML = '<span class="rc-err">' + rcEsc(e.message) + '</span>';
    });
}

function rcUnload(el) {
    (el || rcList).querySelectorAll('video').forEach(v => { v.pause(); v.removeAttribute('src'); v.load(); });
}

// Delete `items` ({match_id, file}) after a confirm, then re-list.
function rcDelete(items, question, btn) {
    if (!items.length || !window.confirm(question)) return;
    rcUnload();
    if (btn) btn.disabled = true;
    fetch('/clips/recorded/delete', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({ items }),
    }).then(r => r.json()).then(d => {
        if (!d.ok) throw new Error(d.error || 'Delete failed.');
        if (d.errors && d.errors.length) window.alert('Some files could not be deleted:\n' + d.errors.join('\n'));
    }).catch(e => window.alert(e.message))
      .finally(() => { if (btn) btn.disabled = false; rcLoad(); });
}

const rcItem = (g, c) => ({ match_id: g.match_id, file: c.file });

rcList.addEventListener('click', e => {
    if (!rcData) return;
    const tr = e.target.closest('tr[data-g]');
    const groupEl = e.target.closest('.rc-group[data-g]');
    const g = groupEl && rcData.matches.filter(x => x.clips.length)[+groupEl.dataset.g];
    if (!g) return;

    if (e.target.closest('.rc-gdel')) {
        e.preventDefault();   // the button sits in <summary>: don't also toggle the group
        rcDelete(g.clips.map(c => rcItem(g, c)),
            'Delete all ' + g.clips.length + ' recorded clip(s) from ' + g.match_id + ' ('
            + rcSize(rcSum(g.clips, 'bytes')) + ')?', e.target.closest('.rc-gdel'));
        return;
    }
    if (!tr) return;
    const c = g.clips[+tr.dataset.c];
    if (e.target.closest('.rc-del')) {
        rcDelete([rcItem(g, c)], 'Delete this recorded clip (' + rcSize(c.bytes) + ')?', e.target.closest('.rc-del'));
        return;
    }
    const play = e.target.closest('.rc-play');
    if (play) {
        const next = tr.nextElementSibling;
        if (next && next.classList.contains('rc-player')) {
            rcUnload(next);
            next.remove();
            play.textContent = '▶ play';
            return;
        }
        tr.insertAdjacentHTML('afterend', '<tr class="rc-player"><td colspan="5">'
            + '<video class="rc-video" controls autoplay preload="metadata" src="'
            + rcEsc(c.url + '?t=' + c.modified) + '"></video></td></tr>');
        play.textContent = '✕ close';
    }
});

// Remember which matches are expanded ('toggle' doesn't bubble - capture it).
rcList.addEventListener('toggle', e => {
    const d = e.target;
    const g = rcData && d.matches && d.matches('.rc-group[data-g]')
        && rcData.matches.filter(x => x.clips.length)[+d.dataset.g];
    if (!g) return;
    if (d.open) rcOpen.add(g.match_id); else rcOpen.delete(g.match_id);
    if (!d.open) rcUnload(d);
}, true);
document.getElementById('rc-refresh').addEventListener('click', rcLoad);
rcAll.addEventListener('click', () => {
    const items = rcData.matches.flatMap(g => g.clips.map(c => rcItem(g, c)));
    const bytes = rcData.matches.reduce((t, g) => t + rcSum(g.clips, 'bytes'), 0);
    rcDelete(items, 'Delete ALL ' + items.length + ' recorded clips (' + rcSize(bytes) + ')? '
        + 'This cannot be undone.', rcAll);
});
rcFrames.addEventListener('click', () => {
    const items = rcData.matches.flatMap(g => g.leftovers.map(l => ({ match_id: g.match_id, file: l.dir })));
    rcDelete(items, 'Delete ' + items.length + ' leftover frame folder(s)? These are raw frames from '
        + 'recordings that did not finish - no finished clip uses them.', rcFrames);
});
rcLoad();

// ── Demo files ──────────────────────────────────────────────────────────
// GET /demos/files lists the original demos (stored .dem.zst once the
// background compressor has reached them); POST /demos/files/delete removes
// them and POST /demos/files/keep keeps one uncompressed (or hands it back to
// the compressor). While compression runs, the list re-polls so the progress
// moves.
const dfSummary = document.getElementById('df-summary');
const dfTable   = document.getElementById('df-table');
const dfOrphans = document.getElementById('df-orphans');
let dfData = null, dfTimer = null;

function dfRender(d) {
    dfData = d;
    const demos = d.demos || [];
    const saved = Math.max(0, d.original_bytes - d.total_bytes);
    let line = demos.length
        ? demos.length + ' demo' + (demos.length === 1 ? '' : 's') + ' · ' + rcSize(d.total_bytes) + ' on disk'
          + (saved > 0 ? ' · ' + rcSize(saved) + ' saved by compression' : '')
        : 'No demo files';
    const nKept = demos.filter(x => x.keep_plain).length;
    if (nKept) line += ' · ' + nKept + ' kept uncompressed';
    if (d.compressing) {
        const c = d.compressing;
        line += ' · compressing ' + Math.min(c.done + 1, c.total) + ' / ' + c.total + '…';
    }
    dfSummary.textContent = line;

    const orphans = demos.filter(x => !x.matches.length);
    dfOrphans.hidden = !orphans.length;
    dfOrphans.textContent = 'Delete demos with no match (' + orphans.length + ', '
        + rcSize(rcSum(orphans, 'bytes')) + ')';

    document.getElementById('df-count').textContent = 'Show demos (' + demos.length + ')';
    document.getElementById('df-meta').textContent = rcSize(d.total_bytes);
    dfTable.innerHTML = demos.map((x, i) => {
        const where = x.matches.length
            ? x.matches.map(m => '<a class="rlink" href="/match?match=' + encodeURIComponent(m.match) + '">'
                + rcEsc(m.map_label || m.match) + '</a> <span class="rc-cid">' + rcEsc(m.played_label) + '</span>').join('<br>')
            : '<span class="rc-gone">no match</span>';
        const size = rcSize(x.bytes) + (x.compressed && x.original_bytes
            ? ' <span class="rc-cid">(was ' + rcSize(x.original_bytes) + ')</span>' : '');
        return '<tr data-i="' + i + '">'
            + '<td>' + where + '<br><span class="rc-cid">' + rcEsc(x.demo) + '</span></td>'
            + '<td class="rc-num">' + size + '</td>'
            + '<td class="rc-num">' + (x.compressed ? 'zstd' : x.keep_plain ? 'plain · kept' : 'plain') + '</td>'
            + '<td class="rc-btns">'
            + (x.keep_plain
                ? '<button type="button" class="cp-btn df-keep" data-keep="0"'
                  + ' title="Let the background compressor store this demo as .dem.zst again">Allow compression</button>'
                : '<button type="button" class="cp-btn df-keep" data-keep="1"'
                  + ' title="Store this demo as a plain .dem and never compress it - more space, but CS2 opens it directly">'
                  + 'Keep uncompressed</button>')
            + '<button type="button" class="cp-btn rc-danger df-del"'
            + ' title="Delete this demo file">🗑</button></td></tr>';
    }).join('');

    clearTimeout(dfTimer);
    if (d.compressing) dfTimer = setTimeout(dfLoad, 3000);
}

function dfLoad() {
    fetch('/demos/files').then(r => r.json()).then(d => {
        if (!d.ok) throw new Error(d.error || 'Could not list demos.');
        dfRender(d);
    }).catch(e => { dfSummary.innerHTML = '<span class="rc-err">' + rcEsc(e.message) + '</span>'; });
}

function dfDelete(names, question, btn) {
    if (!names.length || !window.confirm(question)) return;
    if (btn) btn.disabled = true;
    fetch('/demos/files/delete', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({ items: names.map(demo => ({ demo })) }),
    }).then(r => r.json()).then(d => {
        if (!d.ok) throw new Error(d.error || 'Delete failed.');
        if (d.errors && d.errors.length) window.alert('Some demos could not be deleted:\n' + d.errors.join('\n'));
    }).catch(e => window.alert(e.message))
      .finally(() => { if (btn) btn.disabled = false; dfLoad(); });
}

// Keep uncompressed / Allow compression. Unpacking runs in the request (about
// a second for a match demo), so the button says what is happening.
function dfKeep(x, keep, btn) {
    btn.disabled = true;
    btn.textContent = keep ? 'Unpacking…' : 'Saving…';
    fetch('/demos/files/keep', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({ demo: x.demo, keep }),
    }).then(r => r.json()).then(d => {
        if (!d.ok) throw new Error(d.error || 'Could not change the demo.');
    }).catch(e => window.alert(e.message))
      .finally(() => dfLoad());
}

dfTable.addEventListener('click', e => {
    const keepBtn = e.target.closest('.df-keep');
    if (keepBtn && dfData) {
        dfKeep(dfData.demos[+keepBtn.closest('tr').dataset.i], keepBtn.dataset.keep === '1', keepBtn);
        return;
    }
    const btn = e.target.closest('.df-del');
    if (!btn || !dfData) return;
    const x = dfData.demos[+btn.closest('tr').dataset.i];
    const what = x.matches.length ? x.matches.map(m => m.map_label + ' ' + m.played_label).join(', ') : 'no match';
    dfDelete([x.demo], 'Delete the demo file ' + x.demo + ' (' + what + ', ' + rcSize(x.bytes) + ')?\n\n'
        + 'Stats, 2D replay and highlights keep working. Recording clips, opening it in CS2, '
        + 'refreshing Overwatch and re-processing will need the demo uploaded again.', btn);
});
dfOrphans.addEventListener('click', () => {
    const orphans = dfData.demos.filter(x => !x.matches.length);
    dfDelete(orphans.map(x => x.demo), 'Delete ' + orphans.length + ' demo file(s) that no match uses ('
        + rcSize(rcSum(orphans, 'bytes')) + ')?', dfOrphans);
});
document.getElementById('df-refresh').addEventListener('click', dfLoad);
dfLoad();
