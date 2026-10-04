package jinja

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
	"github.com/cs2viewer/demoinfocs/internal/testutil/repo"
)

// The synthetic cases are compared with what a real Flask app's Jinja
// environment rendered for them - byte-identical, or both renders fail. The
// oracle is Jinja itself, never an expected string written by hand
// (GO_MIGRATION.md §5); its answers are recorded (internal/testutil/oracle),
// so no Python is needed. Each case carries its own template text, which is
// what makes a recording of it stay true.

type renderCase struct {
	Name    string            `json:"name"`
	Files   map[string]string `json:"files"`
	Entry   string            `json:"entry"`
	Context json.RawMessage   `json:"context"`
	Real    bool              `json:"real"` // render from the repo's templates/
}

type renderResult struct {
	Out   string `json:"out"`
	Error string `json:"error"`
}

const oracleScript = `
import json, os, sys, tempfile
sys.path.insert(0, os.getcwd())
import flask, maps
cases = json.loads(sys.stdin.buffer.read().decode('utf-8'))
out = []
for case in cases:
    if case['real']:
        folder = os.path.join(os.getcwd(), 'templates')
    else:
        folder = tempfile.mkdtemp()
        for name, text in case['files'].items():
            with open(os.path.join(folder, name), 'w', encoding='utf-8', newline='') as f:
                f.write(text)
    app = flask.Flask('oracle', template_folder=folder)
    app.jinja_env.filters['map_label'] = maps.label
    app.add_url_rule('/players/<path:name>', 'player_page', lambda name: '')
    app.add_url_rule('/multi', 'multi_round', lambda: '')
    try:
        with app.test_request_context():
            html = flask.render_template(case['entry'], **case['context'])
        out.append({'out': html, 'error': ''})
    except Exception as e:
        out.append({'out': '', 'error': type(e).__name__ + ': ' + str(e)})
sys.stdout.buffer.write(json.dumps(out).encode('utf-8'))
`

func renderWithFlask(t *testing.T, cases []renderCase) []renderResult {
	t.Helper()
	payload, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	out := oracle.Output(t, oracleScript+"\x00"+string(payload))
	var res []renderResult
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("oracle output: %v", err)
	}
	return res
}

func goEnv(dir string) *Environment {
	env := New(dir)
	env.Filters["map_label"] = func(v any, _ []any, _ *pyval.Dict) (any, error) {
		return maps.Label(pyval.Str(v)), nil
	}
	env.Globals["url_for"] = URLFor(map[string]Route{
		"static":      {Rule: "/static/<path:filename>"},
		"player_page": {Rule: "/players/<path:name>"},
		"multi_round": {Rule: "/multi"},
	})
	return env
}

func renderWithGo(t *testing.T, c renderCase) renderResult {
	t.Helper()
	dir := filepath.Join(repo.Root(t), "templates")
	if !c.Real {
		dir = t.TempDir()
		for name, text := range c.Files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctxVal, err := pyval.Loads(c.Context)
	if err != nil {
		t.Fatalf("%s: context: %v", c.Name, err)
	}
	ctx := map[string]any{}
	d := ctxVal.(*pyval.Dict)
	for _, k := range d.Keys() {
		ctx[k], _ = d.Get(k)
	}
	out, err := goEnv(dir).Render(c.Entry, ctx)
	if err != nil {
		return renderResult{Error: err.Error()}
	}
	return renderResult{Out: out}
}

func one(name, tmpl, ctx string) renderCase {
	return renderCase{Name: name, Files: map[string]string{"t.html": tmpl}, Entry: "t.html", Context: json.RawMessage(ctx)}
}

func syntheticCases() []renderCase {
	return []renderCase{
		one("text-and-trailing-newline", "hello\n  world\n\n", `{}`),
		one("escaping", `{{ s }}|{{ s|lower }}|{{ n }}|{{ f }}|{{ z }}|{{ none }}|{{ t }}|{{ missing }}.`,
			`{"s": "<A href=\"x\">&'O'</A>", "n": 3, "f": 80.0, "z": 0.1, "t": true}`),
		one("whitespace-control", "a  \n  {%- if x %}  b  {% endif -%}  \n c {{- ' d ' -}} e\n{# comment -#}\n  f",
			`{"x": 1}`),
		one("if-elif-else", `{% for v in vals %}{% if v > 2 %}big{% elif v == 2 %}two{% else %}small{% endif %},{% endfor %}`,
			`{"vals": [1, 2, 3, 2.0, 2.5]}`),
		one("loops", `{% for k, v in d.items() %}{{ k }}={{ v }}{{ ', ' if not loop.last }}{% endfor %}|`+
			`{% for key, label in [('a','A'),('b','B')] %}{{ loop.index }}{{ key }}{{ label }}{% endfor %}|`+
			`{% for x in [] %}x{% else %}empty{% endfor %}|{% for c in 'héllo' %}{{ c }}.{% endfor %}`,
			`{"d": {"zeta": 1, "alpha": 2.5, "mid": null}}`),
		one("undefined", `[{{ u }}][{{ u|length }}][{{ u|join(',') }}][{% if u %}t{% else %}f{% endif %}]`+
			`[{{ u is defined }}][{{ u is none }}][{{ u is not none }}][{{ 'x' if u }}][{{ u == u }}]`, `{}`),
		one("set-and-dict-fallback", `{% set rt = r or {} %}{% if rt.a is not none %}A{% endif %}{% if rt.b and 'x' in rt.b %}B{% endif %}`,
			`{"r": null}`),
		one("numbers", `{{ 7 / 2 }} {{ 7 // 2 }} {{ -7 // 2 }} {{ 7 % 3 }} {{ 2 ** 10 }} {{ 1 + 2.0 }} {{ x / 1048576 }} {{ l|length - 3 }}`,
			`{"x": 123456789, "l": [1,2,3,4,5]}`),
		one("format", `{{ '%.0f'|format(a) }} {{ '%.1f'|format(b) }} {{ '%.2f'|format(c) }} {{ '%.1f'|format(n / 1048576) }}`,
			`{"a": 2.5, "b": 0.05, "c": 1.005, "n": 5000000}`),
		one("strings", `{{ w.replace('weapon_','').replace('_',' ') }}|{{ f[:-5] }}|{{ l[:2] }}|{{ c|capitalize }}|{{ ts|join(' ') }}|{{ ts|join(', ') }}`,
			`{"w": "weapon_m4a1_silencer", "f": "de_dust2_20260612_2220_mm.json", "l": [1,2,3], "c": "rIFLE", "ts": ["a<b", "c"]}`),
		one("urlencode", `{{ s|urlencode }} {{ (m + '.json')|urlencode }} {{ 5|urlencode }}`,
			`{"s": "a b/c?&=é<>#%", "m": "de_mirage_x"}`),
		one("tojson", `<script>window.X = {{ v|tojson }}; window.Y = {{ n|tojson }};</script>`,
			`{"v": [{"file": "x</script><b>&'é😀", "label": 2.0, "a": null, "z": [true, 1]}], "n": "Q\u2028"}`),
		one("map-label-and-url-for", `{{ m|map_label }} {{ url_for('static', filename='a b.js') }} {{ url_for('player_page', name=n) }} {{ url_for('multi_round', scope='all') }}`,
			`{"m": "de_dust", "n": "a b/c?&é<"}`),
		one("comparisons", `{{ 1 == 1.0 }} {{ 'a' < 'b' }} {{ 3 in [1,3] }} {{ 'x' not in 'abc' }} {{ none == none }} {{ [1] == [1] }} {{ 1 < 2 < 3 }}`, `{}`),
		one("and-or-values", `{{ a or 'dflt' }}|{{ a and 'yes' }}|{{ b or 'dflt' }}|{{ not b }}|{{ n or '·' }}`, `{"a": 0, "b": "val", "n": 0}`),
		{Name: "extends", Entry: "child.html", Context: json.RawMessage(`{"x": "X"}`), Files: map[string]string{
			"base.html":  "<title>{% block title %}Base{% endblock %}</title>\n{% block content %}default{% endblock %}\n{% if x %}[{{ x }}]{% endif %}\n",
			"child.html": "{% extends \"base.html\" %}\n{% block title %}Child {{ x }}{% endblock %}\nignored text\n{% block content %}\n  body\n{% endblock %}\n",
		}},
		one("error-format-undefined", `{{ '%.2f'|format(u) }}`, `{}`),
		one("error-attr-of-undefined", `{{ u.x.y }}`, `{}`),
		one("error-order-none", `{% if n >= 1 %}x{% endif %}`, `{"n": null}`),
	}
}

func TestSyntheticTemplatesMatchJinja(t *testing.T) {
	compareRenders(t, syntheticCases())
}

func compareRenders(t *testing.T, cases []renderCase) {
	t.Helper()
	for _, c := range cases {
		if !json.Valid(c.Context) {
			t.Fatalf("%s: test context is not valid JSON", c.Name)
		}
	}
	want := renderWithFlask(t, cases)
	for i, c := range cases {
		got := renderWithGo(t, c)
		w := want[i]
		switch {
		case w.Error != "" && got.Error != "":
			continue // both failed; messages differ by language
		case w.Error != "":
			t.Errorf("%s: jinja raised %q but Go rendered %q", c.Name, w.Error, clip(got.Out))
		case got.Error != "":
			t.Errorf("%s: Go failed (%s) but jinja rendered %q", c.Name, got.Error, clip(w.Out))
		case got.Out != w.Out:
			t.Errorf("%s: output differs\n%s", c.Name, firstDiff(w.Out, got.Out))
		}
	}
}

func clip(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

func firstDiff(want, got string) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	lo := max(0, i-120)
	return "jinja: " + clipAt(want, lo, i+120) + "\n   go: " + clipAt(got, lo, i+120)
}

func clipAt(s string, lo, hi int) string {
	if lo > len(s) {
		return ""
	}
	return s[lo:min(hi, len(s))]
}

// TestRepoTemplatesRender renders the real templates/ with contexts shaped
// like the ones the server passes, including the awkward values (None
// ratings, empty lists, non-ASCII names, a missing rankedTiming).
//
// Until the Python app was removed these were compared byte-for-byte with
// Flask's render. That cannot be recorded: templates/ changes, and a snapshot
// of yesterday's HTML would fail on every edit while proving nothing. What is
// checked instead is what the comparison protected - every page renders
// through this package's Jinja subset, and the hostile values injected below
// (a "<x>" in a player name, a "</script>" in a map name) never reach the
// page unescaped.
func TestRepoTemplatesRender(t *testing.T) {
	player := `"name": "МасяК <x>", "steam_id": "7656", "matches": 3, "kills": 50, "deaths": 40, "assists": 9,
		"kd": 1.25, "adr": 80.0, "hsPct": 0, "utilRating": null, "rating": 1.07, "wins": 2, "losses": 1, "winPct": 67,
		"rank": {"rank_type": 11, "rank": 15300}, "rankLabel": "15,300",
		"topMaps": [{"map": "de_dust", "n": 2}],
		"maps": [{"map": "de_dust", "n": 2, "wins": 1, "losses": 1, "winPct": 50, "rank": null, "rankLabel": null},
		         {"map": "de_mirage", "n": 1, "wins": 1, "losses": 0, "winPct": 100, "rank": {"rank_type": 12, "rank": 9}, "rankLabel": "Gold Nova Master"}],
		"weapons": [{"weapon": "weapon_m4a1_silencer", "shots": 100, "hits": 23, "kills": 9, "acc": 23.0}],
		"teammates": [{"name": "bob", "games": 2, "wins": 1, "winPct": 50}],
		"files": ["de_dust_20260612_2220_mm.json", "de_mirage_20260613_1516_mm.json"]`
	timing := `"timing": {"time_to_kill": 0.412, "time_to_shoot": null, "time_to_damage": 0.3, "spotted_acc": {"rifle": 31.5, "pistol": 20.0}, "matches": 1}`
	cases := []renderCase{
		{Name: "players", Real: true, Entry: "players.html", Context: json.RawMessage(`{"nav_active": "players", "players": [{` + player + `}, {"name": "zed", "matches": 1, "kills": 0, "deaths": 0, "assists": 0, "adr": 0, "hsPct": 0, "utilRating": 55.5, "rating": null}]}`)},
		{Name: "players-empty", Real: true, Entry: "players.html", Context: json.RawMessage(`{"nav_active": "players", "players": []}`)},
		{Name: "player-with-timing", Real: true, Entry: "player.html", Context: json.RawMessage(`{"nav_active": "players", "p": {` + player + `, ` + timing + `, "rankedTiming": {"time_to_kill": 0.5, "time_to_shoot": 0.25, "time_to_damage": null, "spotted_acc": {"rifle": 30.0}}}}`)},
		{Name: "player-no-timing", Real: true, Entry: "player.html", Context: json.RawMessage(`{"nav_active": "players", "p": {` + player + `, "timing": null, "rankedTiming": null}}`)},
		{Name: "player-timing-no-ranked", Real: true, Entry: "player.html", Context: json.RawMessage(`{"nav_active": "players", "p": {` + player + `, ` + timing + `, "rankedTiming": null}}`)},
		{Name: "viewer", Real: true, Entry: "index.html", Context: json.RawMessage(`{"match_file": "de_x_20260101_0000_mm.json", "nav_active": "viewer"}`)},
		{Name: "match-none", Real: true, Entry: "match.html", Context: json.RawMessage(`{"match_file": null, "nav_active": "match"}`)},
		{Name: "multi", Real: true, Entry: "multi.html", Context: json.RawMessage(`{"match_file": "", "match_ctx_dynamic": true, "nav_active": "analyser",
			"matches": [{"file": "de_x_20260101_0000_mm.json", "label": "2026-01-01 00:00", "mode": "mm", "map": "de_x</script>"}],
			"scope": {"kind": "all", "files": [], "map": "de_x", "entry": ""}}`)},
		{Name: "preprocessor", Real: true, Entry: "preprocessor.html", Context: json.RawMessage(`{"nav_active": "matches", "maps": ["de_dust2", "de_mirage"], "modes": ["MM", "PREM"], "all_tags": ["x"],
			"matches": [{"file": "de_dust_20260612_2220_mm.json", "stem": "de_dust_20260612_2220_mm", "demo": "a b.dem", "map": "de_dust2", "map_raw": "de_dust", "map_label": "Dust 2",
			"mode": "mm", "mode_label": "PREM", "played_epoch": 1781300400, "played_label": "2026-06-12 22:20", "processed_epoch": 0, "processed_label": "unknown", "tags": ["scrim", "<b>"], "comment": "hi"}]}`)},
		{Name: "overwatch", Real: true, Entry: "overwatch.html", Context: json.RawMessage(`{"nav_active": "overwatch", "dash": {
			"suspects": [{"steam_id": "1", "name": "Ab", "band": "premier_15k_20k", "band_label": "Premier 15k–20k", "band_tier": "p-purple", "matches": 2, "kills": 30,
				"n_high": 1, "n_elevated": 0, "peak_level": "high", "z_mean": 2.5, "z_max": 4.0, "persistent": [{"key": "k", "label": "Snap", "n": 2, "pooled": null},
				{"key": "k2", "label": "B", "n": 2}, {"key": "k3", "label": "C", "n": 2}, {"key": "k4", "label": "D", "n": 2}], "flags99_once": 1, "label": "cheater", "priority": 825.0},
				{"steam_id": "2", "name": "cd", "band": "unbanded", "band_label": "Unbanded", "band_tier": "", "matches": 1, "kills": 3, "n_high": 0, "n_elevated": 0,
				"peak_level": "low", "z_mean": 0.0, "z_max": 0.0, "persistent": [], "flags99_once": 0, "label": null, "priority": 0.0}],
			"by_id": {}, "labels": [{"steam_id": "1", "name": "Ab", "label": "cheater", "updated": 5, "matches": 2}], "label_counts": {"cheater": 1},
			"pro_matches": ["de_x_20260101_0000_mm", "de_y"],
			"baseline": {"bands": [{"band": "all", "label": "All", "tier": "", "samples": 12, "players": 4, "matches": 2, "thin": true}], "min_baseline": 20,
				"cheat_players": 0, "cheat_samples": 0, "suspicious_labeled": 0, "clean_labeled": 0},
			"coverage": {"total": 3, "analyzed": 2, "raw_only": 1, "unanalyzed": 1}}}`)},
		{Name: "settings", Real: true, Entry: "settings.html", Context: json.RawMessage(`{"nav_active": "settings",
			"info": {"version": "1.0.0", "data_dir": "C:\\data", "match_count": 2, "total_bytes": 5000000, "overwatch_bin": true, "parser_bin": false},
			"clip_settings": {"cs2_game_dir": null, "hlae_path": null, "ffmpeg_path": "C:\\ff.exe", "vac_risk_ack": false, "clip_width": null, "clip_height": null,
				"clip_hud": false, "clip_crosshair": true, "ready": false, "resolution_is_custom": false,
				"resolution_presets": [{"label": "Game default", "width": null, "height": null, "mb_per_second": null}, {"label": "1920 x 1080 (16:9)", "width": 1920, "height": 1080, "mb_per_second": 398}]},
			"assets": {"present": true, "kinds": {"skillgroups": 20, "map_icons": 3, "overheadmaps": 0, "equipment": 1, "deathnotice": 0, "premier": 8}, "total": 32},
			"zones": {"present": true, "extracted": ["de_dust2"], "calibrated": ["de_dust2", "de_mirage"], "missing": ["de_mirage"]},
			"clip_risk_notice": "HLAE <injects>", "source2viewer_cli": null, "cs2_game_dir": null,
			"asset_kinds": ["skillgroups", "map_icons", "overheadmaps", "equipment", "deathnotice", "premier"]}`)},
	}
	for _, c := range cases {
		res := renderWithGo(t, c)
		switch {
		case res.Error != "":
			t.Errorf("%s: %s", c.Name, res.Error)
		case strings.TrimSpace(res.Out) == "":
			t.Errorf("%s: rendered nothing", c.Name)
		case strings.Contains(res.Out, "МасяК <x>") || strings.Contains(res.Out, "de_x</script>"):
			t.Errorf("%s: an injected value reached the page unescaped", c.Name)
		}
	}
}
