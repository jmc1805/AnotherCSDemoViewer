package webserver

// Moment verdicts: the user's Cheat / Legit / Unsure on one Overwatch
// flagged moment, stored in analysis_data/moment_verdicts.json.
//
// They reach exactly two places, and deliberately not a third:
//   - live, the ORDER of the flagged-moments list (rankMoments): a reason
//     the user keeps judging legit sinks, one they keep judging cheat rises.
//     Display only, so the calibrated level is untouched;
//   - offline, the kill model's training set.
//
// They never touch the scoring live. The level is calibrated against a null
// only because its weights and thresholds are fixed before a player is
// scored.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/analysis/overwatch"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/stats"
)

// Verdict values. Unsure records that a moment was reviewed and is never a
// label: it counts toward nothing but the report's "reviewed" total.
const (
	VerdictCheat  = "cheat"
	VerdictLegit  = "legit"
	VerdictUnsure = "unsure"
)

// verdictPrior is the shrinkage strength of a reason's precision toward the
// pooled precision: a reason needs about this many verdicts of its own
// before its multiplier moves halfway to what they say.
const verdictPrior = 10.0

// verdictFactorMin/Max clamp a reason's ranking multiplier, so no amount of
// verdicts can bury a reason entirely or let one swamp the base weight.
const (
	verdictFactorMin = 0.25
	verdictFactorMax = 4.0
)

// MomentVerdict is one stored verdict. Match/SteamID/Kind/Tick repeat the
// key so a reader never parses keys. Reasons and Prob are
// copied from the moment when the verdict was given, so neither the report
// nor the ranking re-derives them from a cache that may have changed since.
type MomentVerdict struct {
	Match   string   `json:"match"`
	SteamID string   `json:"steam_id"`
	Kind    string   `json:"kind"`
	Tick    int      `json:"tick"`
	Verdict string   `json:"verdict"`
	Reasons []string `json:"reasons"`
	Prob    *float64 `json:"prob,omitempty"`
	Name    string   `json:"name,omitempty"`
	Updated int64    `json:"updated"`
}

// momentVerdictKey is the store key. A raw kill index would not survive a
// re-extraction; the attacker and the tick do.
func momentVerdictKey(matchID, steamID, kind string, tick int) string {
	return matchID + "|" + steamID + "|" + kind + "|" + strconv.Itoa(tick)
}

func (s *Server) momentVerdictsPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "moment_verdicts.json")
}

// loadMomentVerdicts reads the store; a missing or unreadable file is empty.
func (s *Server) loadMomentVerdicts() map[string]MomentVerdict {
	out := map[string]MomentVerdict{}
	raw, err := os.ReadFile(s.momentVerdictsPath())
	if err != nil {
		return out
	}
	if json.Unmarshal(raw, &out) != nil {
		return map[string]MomentVerdict{}
	}
	return out
}

// reasonTally counts verdicts per reason key. A moment with two reasons
// counts toward both.
type reasonTally struct{ cheat, legit, unsure int }

// verdictTallies returns the per-reason counts and the pooled ones (each
// moment once).
func verdictTallies(vs map[string]MomentVerdict) (map[string]reasonTally, reasonTally) {
	per := map[string]reasonTally{}
	var all reasonTally
	add := func(t *reasonTally, v string) {
		switch v {
		case VerdictCheat:
			t.cheat++
		case VerdictLegit:
			t.legit++
		case VerdictUnsure:
			t.unsure++
		}
	}
	for _, v := range vs {
		add(&all, v.Verdict)
		for _, r := range v.Reasons {
			t := per[r]
			add(&t, v.Verdict)
			per[r] = t
		}
	}
	return per, all
}

// reasonFactors is each judged reason's ranking multiplier: its precision
// (share of cheat among cheat+legit) shrunk toward the pooled precision by
// verdictPrior, divided by the pooled precision, clamped. A reason with no
// cheat/legit verdict has no entry (factor 1).
func reasonFactors(vs map[string]MomentVerdict) map[string]float64 {
	per, all := verdictTallies(vs)
	// Laplace-smoothed, so one verdict cannot make the pooled precision 0 or 1.
	p0 := (float64(all.cheat) + 1) / (float64(all.cheat+all.legit) + 2)
	out := map[string]float64{}
	for r, t := range per {
		n := t.cheat + t.legit
		if n == 0 {
			continue
		}
		shrunk := (float64(t.cheat) + verdictPrior*p0) / (float64(n) + verdictPrior)
		f := shrunk / p0
		if f < verdictFactorMin {
			f = verdictFactorMin
		} else if f > verdictFactorMax {
			f = verdictFactorMax
		}
		out[r] = f
	}
	return out
}

// momentFactor is the mean multiplier over a moment's reasons.
func momentFactor(m overwatch.Moment, factors map[string]float64) float64 {
	if len(m.Reasons) == 0 {
		return 1
	}
	sum := 0.0
	for _, r := range m.Reasons {
		if f, ok := factors[r]; ok {
			sum += f
		} else {
			sum++
		}
	}
	return sum / float64(len(m.Reasons))
}

// rankMoments merges a player's shown moments with the pool behind them and
// picks the list again by weight x reason factor, with buildMoments' own
// quotas: up to half the slots for streaks, the rest for kills. A moment the
// user already judged in this match is always kept, so a verdict never makes
// its own row vanish. With no verdicts every factor is 1 and the result is
// shown unchanged (TestRankMomentsWithoutVerdictsIsIdentity).
func rankMoments(shown, pool []overwatch.Moment, judged func(overwatch.Moment) bool, factors map[string]float64) []overwatch.Moment {
	if len(factors) == 0 && len(pool) == 0 {
		return shown
	}
	var kills, streaks []overwatch.Moment
	for _, list := range [][]overwatch.Moment{shown, pool} {
		for _, m := range list {
			if m.Kind == overwatch.MomentTrack {
				streaks = append(streaks, m)
			} else {
				kills = append(kills, m)
			}
		}
	}
	half := overwatch.MaxMoments / 2
	streakQuota := min(half, len(streaks))
	killQuota := min(overwatch.MaxMoments-streakQuota, len(kills))

	pick := func(cands []overwatch.Moment, quota int) []overwatch.Moment {
		score := func(m overwatch.Moment) float64 { return m.Weight * momentFactor(m, factors) }
		// Stable: equal scores keep buildMoments' order, which is what makes
		// the no-verdict case the identity.
		sort.SliceStable(cands, func(i, j int) bool { return score(cands[i]) > score(cands[j]) })
		keep := make([]bool, len(cands))
		n := 0
		for i, m := range cands {
			if judged(m) {
				keep[i] = true
				n++
			}
		}
		for i := range cands {
			if n >= quota {
				break
			}
			if !keep[i] {
				keep[i] = true
				n++
			}
		}
		out := make([]overwatch.Moment, 0, n)
		for i, m := range cands {
			if keep[i] {
				out = append(out, m)
			}
		}
		return out
	}
	return append(pick(kills, killQuota), pick(streaks, streakQuota)...)
}

// applyMomentVerdicts re-ranks every player's moments in place and empties
// the pool, which is never sent to the page.
func applyMomentVerdicts(result *overwatch.Result, matchID string, vs map[string]MomentVerdict) {
	factors := reasonFactors(vs)
	for i := range result.Players {
		p := &result.Players[i]
		judged := func(m overwatch.Moment) bool {
			_, ok := vs[momentVerdictKey(matchID, p.SteamID, m.Kind, m.Tick)]
			return ok
		}
		p.Moments = rankMoments(p.Moments, p.MomentPool, judged, factors)
		p.MomentPool = nil
	}
}

// POST /overwatch/moment-verdict {match, steam_id, kind, tick, verdict|null,
// reasons, prob, name}. null clears. The .overwatch.json cache is left alone:
// nothing in Analyze reads verdicts.
func (s *Server) handleMomentVerdict(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	match := pyBasename(pyval.Str(body.GetOr("match", "")))
	steamID := strings.TrimSpace(pyval.Str(body.GetOr("steam_id", "")))
	kind := pyval.Str(body.GetOr("kind", ""))
	tickV, hasTick := body.Get("tick")
	tick, tickOK := pyval.AsInt(tickV)
	if !strings.HasSuffix(match, ".json") || steamID == "" || !hasTick || !tickOK {
		s.jsonError(w, http.StatusBadRequest, "missing match, steam_id or tick")
		return
	}
	if kind != overwatch.MomentKill && kind != overwatch.MomentTrack {
		s.jsonError(w, http.StatusBadRequest, "invalid kind")
		return
	}
	verdict := body.GetOr("verdict", nil)
	switch verdict {
	case VerdictCheat, VerdictLegit, VerdictUnsure, nil:
	default:
		s.jsonError(w, http.StatusBadRequest, "invalid verdict")
		return
	}
	var reasons []string
	if rl, ok := body.GetOr("reasons", nil).([]any); ok {
		for _, rv := range rl {
			if rs, ok := rv.(string); ok && rs != "" {
				reasons = append(reasons, rs)
			}
		}
	}
	if reasons == nil {
		reasons = []string{}
	}
	var prob *float64
	if pv, ok := pyval.AsFloat(body.GetOr("prob", nil)); ok {
		prob = &pv
	}
	matchID := strings.TrimSuffix(match, ".json")
	key := momentVerdictKey(matchID, steamID, kind, int(tick))

	s.momentVerdictsLock.Lock()
	vs := s.loadMomentVerdicts()
	if verdict == nil {
		delete(vs, key)
	} else {
		vs[key] = MomentVerdict{
			Match: matchID, SteamID: steamID, Kind: kind, Tick: int(tick),
			Verdict: verdict.(string), Reasons: reasons, Prob: prob,
			Name:    strings.TrimSpace(pyval.Str(body.GetOr("name", ""))),
			Updated: time.Now().Unix(),
		}
	}
	err := saveJSONFile(s.momentVerdictsPath(), vs, 2)
	s.momentVerdictsLock.Unlock()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "key", key, "verdict", verdict))
}

// modelBuckets split the model reason's verdicts by the kill model's
// probability, which is what says whether its threshold sits too low on
// this corpus.
var modelBuckets = []struct {
	label  string
	lo, hi float64
}{{"< 0.75", 0, 0.75}, {"0.75-0.90", 0.75, 0.90}, {"≥ 0.90", 0.90, 1.01}}

// GET /overwatch/moment-verdicts - the precision report: per reason the
// cheat/legit/unsure counts, the precision with a 95% Wilson interval, and
// the ranking multiplier currently applied.
func (s *Server) handleMomentVerdictReport(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	vs := s.loadMomentVerdicts()
	per, all := verdictTallies(vs)
	factors := reasonFactors(vs)
	row := func(label string, t reasonTally, factor any) *pyval.Dict {
		d := pyval.NewDict("reason", label, "cheat", t.cheat, "legit", t.legit, "unsure", t.unsure,
			"precision", nil, "lo", nil, "hi", nil, "factor", factor)
		if n := t.cheat + t.legit; n > 0 {
			lo, hi, _ := stats.WilsonInterval(t.cheat, n, 1.96)
			d.Set("precision", pyval.Round(float64(t.cheat)/float64(n), 3))
			d.Set("lo", pyval.Round(lo, 3))
			d.Set("hi", pyval.Round(hi, 3))
		}
		return d
	}
	reasons := make([]string, 0, len(per))
	for k := range per {
		reasons = append(reasons, k)
	}
	sort.Strings(reasons)
	rows := make([]any, 0, len(reasons))
	for _, k := range reasons {
		var f any
		if v, ok := factors[k]; ok {
			f = pyval.Round(v, 2)
		}
		rows = append(rows, row(k, per[k], f))
	}
	buckets := make([]any, 0, len(modelBuckets))
	for _, b := range modelBuckets {
		var t reasonTally
		for _, v := range vs {
			if v.Prob == nil || *v.Prob < b.lo || *v.Prob >= b.hi {
				continue
			}
			switch v.Verdict {
			case VerdictCheat:
				t.cheat++
			case VerdictLegit:
				t.legit++
			case VerdictUnsure:
				t.unsure++
			}
		}
		buckets = append(buckets, row(b.label, t, nil))
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict(
		"ok", true, "total", len(vs), "all", row("all", all, nil),
		"reasons", rows, "model_buckets", buckets, "prior", verdictPrior))
}
