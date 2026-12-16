/**
 * customclips.js - the "My clips" list: windows the user saved themselves
 * (internal/webserver/customclips.go), rendered as ordinary moment rows so
 * recording, the saved-clip box, the short-clip warning and the CS2 jump are
 * exactly the ones every other list has.
 *
 * Used by the 2D viewer (marks in/out on the timeline) and the match page's
 * Highlights tab (a round + m:ss form). Requires, loaded first:
 *   fmt.logic.js, momentrow.logic.js, clipbox.js, momentrow.js
 *
 * Rows are appended and removed in place, never re-rendered as a whole: a
 * row that is mid-recording holds the element its status poll writes into,
 * and a full re-render on the next save would orphan that poll's output.
 */
const CustomClips = (() => {
    'use strict';

    function mount(root, opts) {
        const o = Object.assign({ idPrefix: 'cc', actions: ['record', 'demo', 'delete'] }, opts || {});
        let rows = [];          // in display order
        let seq = 0;            // row-id counter: ids stay unique as rows come and go
        const midOf = new Map(); // clip id -> row id

        const changed = () => { if (o.onChange) o.onChange(rows.slice()); };

        function append(row) {
            const index = seq++;
            const mid = o.idPrefix + '-' + index;
            midOf.set(row.id, mid);
            rows.push(row);
            root.insertAdjacentHTML('beforeend', MomentRowLogic.rowHtml(row, {
                idPrefix: o.idPrefix, index, matchFile: o.matchFile,
                actions: o.actions, showPlayer: true,
            }));
            if (row.clip_url) {
                ClipBox.prime({
                    url: row.clip_url,
                    recordBtn: root.querySelector('.clip-record-btn[data-rid="' + mid + '"]'),
                    closeBtn: root.querySelector('.clip-close-btn[data-rid="' + mid + '"]'),
                    deleteBtn: root.querySelector('.clip-delete-btn[data-rid="' + mid + '"]'),
                });
            }
            return mid;
        }

        function remove(id) {
            const mid = midOf.get(id);
            const item = mid && root.querySelector('.hl-item[data-mid="' + mid + '"]');
            if (item) { MomentRow.teardownRow(root, item); item.remove(); }
            midOf.delete(id);
            rows = rows.filter(r => r.id !== id);
        }

        function onDelete(id, btn) {
            if (!window.confirm('Delete this saved clip? Its recording is deleted too, unless '
                + 'another saved clip uses the same window and player.')) return;
            btn.disabled = true;
            post('/clips/custom/delete', { match: o.matchFile, id })
                .then(d => { remove(id); changed(); if (o.onDeleted) o.onDeleted(d); })
                .catch(e => { btn.disabled = false; window.alert(e.message); });
        }

        MomentRow.wire(root, { matchFile: o.matchFile, matchData: o.matchData, onDelete });

        function post(url, body) {
            return fetch(url, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body),
            }).then(r => r.json()).then(d => {
                if (!d.ok) throw new Error(d.error || 'Request failed.');
                return d;
            });
        }

        /**
         * Fetch the saved list and render it from scratch (page load only).
         * Resolves to {rows, roster}: the roster is the server's, the same
         * one a save validates the POV against.
         */
        function load() {
            return fetch('/clips/custom?match=' + encodeURIComponent(o.matchFile))
                .then(r => r.json())
                .then(d => {
                    if (!d.ok) throw new Error(d.error || 'Could not load saved clips.');
                    MomentRow.teardown(root);
                    root.innerHTML = '';
                    rows = []; midOf.clear();
                    (d.clips || []).forEach(append);
                    changed();
                    return { rows: rows.slice(), roster: d.roster || [] };
                });
        }

        /**
         * Save a window {name, start_tick, end_tick, focus_player}; with
         * `record`, start recording it at once through the row's own record
         * button, so progress and the finished clip appear in that row.
         */
        function save(body, record) {
            return post('/clips/custom', Object.assign({ match: o.matchFile }, body)).then(d => {
                const mid = append(d.clip);
                changed();
                if (record) {
                    const btn = root.querySelector('.clip-record-btn[data-rid="' + mid + '"]');
                    if (btn) MomentRow.startRecording(root, btn, { matchFile: o.matchFile });
                }
                return d.clip;
            });
        }

        /** The saved row an element inside the list belongs to, or null. */
        function rowOf(el) {
            const item = el && el.closest && el.closest('.hl-item[data-mid]');
            if (!item || !root.contains(item)) return null;
            for (const [id, mid] of midOf) {
                if (mid === item.dataset.mid) return rows.find(r => r.id === id) || null;
            }
            return null;
        }

        return { load, save, rowOf, rows: () => rows.slice() };
    }

    return { mount };
})();
