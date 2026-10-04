// Command owvalidate measures how the Overwatch levels behave on real data:
// is p_null calibrated, and do the levels separate labelled cheaters from
// labelled clean players? It reads the per-match .overwatch.json caches and
// analysis_data/labels.json and changes nothing.
//
//	go run ./tools/owvalidate                   # the checkout's data/
//	go run ./tools/owvalidate -data <dir>       # any CS2VIEWER_DATA_DIR
//	go run ./tools/owvalidate -processed <dir> -labels <file>
//
// Three questions, in the order they can be trusted:
//
//  1. Calibration. p_null is "the chance a clean player shows a trait this
//     extreme". Over players nobody labelled a cheater, the share with
//     p_null <= alpha should be at or below alpha for every alpha. Above it
//     means the null is wrong somewhere (or the pool is full of unlabelled
//     cheaters) - the one check that needs no labels at all.
//  2. Per-feature flag rates, the same check one feature at a time.
//  3. Separation: cheater- vs clean-labelled player-matches - how many of each
//     are elevated/high, and the AUC of p_null with its standard error. With
//     fewer than minPerClass player-matches a side, the tool prints the
//     numbers but says they cannot support a claim; that is the normal state
//     of a local corpus, and building a real validation set means importing
//     demos of known (banned) cheaters and labelling them.
//
// Caches written before Schema 6 carry no p_null and are counted separately.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/overwatch"
)

const minPerClass = 20

type feature struct {
	Key    string   `json:"key"`
	P      *float64 `json:"p"`
	Scored bool     `json:"scored"`
}

type player struct {
	SteamID  string    `json:"steam_id"`
	Name     string    `json:"name"`
	Level    string    `json:"level"`
	Kills    int       `json:"kills"`
	PNull    *float64  `json:"p_null"`
	Features []feature `json:"features"`
}

type result struct {
	OK      bool     `json:"ok"`
	Schema  int      `json:"schema"`
	Match   string   `json:"match"`
	Players []player `json:"players"`
}

type row struct {
	match string
	p     player
	label string
}

func main() {
	dataDir := flag.String("data", "data", "data dir (CS2VIEWER_DATA_DIR)")
	processed := flag.String("processed", "", "processed_matches dir (default <data>/processed_matches)")
	labelsPath := flag.String("labels", "", "labels.json (default <data>/analysis_data/labels.json)")
	flag.Parse()
	if *processed == "" {
		*processed = filepath.Join(*dataDir, "processed_matches")
	}
	if *labelsPath == "" {
		*labelsPath = filepath.Join(*dataDir, "analysis_data", "labels.json")
	}

	labels := map[string]string{}
	if b, err := os.ReadFile(*labelsPath); err == nil {
		var raw map[string]struct {
			Label string `json:"label"`
		}
		if json.Unmarshal(b, &raw) == nil {
			for id, v := range raw {
				labels[id] = v.Label
			}
		}
	}

	files, _ := filepath.Glob(filepath.Join(*processed, "*.overwatch.json"))
	sort.Strings(files)
	var rows []row
	stale := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r result
		if json.Unmarshal(b, &r) != nil || !r.OK {
			continue
		}
		if r.Schema < 6 {
			stale++
			continue
		}
		for _, p := range r.Players {
			rows = append(rows, row{match: r.Match, p: p, label: labels[p.SteamID]})
		}
	}
	fmt.Printf("Read %d Overwatch caches (%d written before Schema 6, skipped - open their tab or rebuild the baseline).\n",
		len(files), stale)
	fmt.Printf("%d player-matches.\n\n", len(rows))
	if len(rows) == 0 {
		return
	}

	levels := map[string]int{}
	fewKills := 0
	for _, r := range rows {
		levels[r.p.Level]++
		if r.p.Level == "insufficient" && r.p.Kills < overwatch.MinKillsForFlags {
			fewKills++
		}
	}
	fmt.Println("Levels:")
	for _, l := range []string{"high", "elevated", "low", "insufficient", "verified_pro"} {
		fmt.Printf("  %-13s %4d", l, levels[l])
		if l == "insufficient" && levels[l] > 0 {
			fmt.Printf("   (%d under %d kills, %d with no baseline of %d yet)", fewKills,
				overwatch.MinKillsForFlags, levels[l]-fewKills, overwatch.MinBaselineForFlags)
		}
		fmt.Println()
	}

	// 1. Calibration over everyone not labelled cheater/suspicious.
	var nullP []float64
	for _, r := range rows {
		if r.label == "cheater" || r.label == "suspicious" || r.p.PNull == nil || r.p.Level == "verified_pro" {
			continue
		}
		nullP = append(nullP, *r.p.PNull)
	}
	fmt.Printf("\n1. Calibration of p_null over %d player-matches not labelled cheater/suspicious\n", len(nullP))
	fmt.Println("   (each observed share should be at or below alpha):")
	for _, a := range []float64{0.5, 0.2, 0.1, 0.05, 0.01, 0.005} {
		k := 0
		for _, p := range nullP {
			if p <= a {
				k++
			}
		}
		share := float64(k) / float64(max(len(nullP), 1))
		mark := ""
		if share > a+2*math.Sqrt(a*(1-a)/float64(max(len(nullP), 1))) {
			mark = "   <- above alpha by more than 2 SE"
		}
		fmt.Printf("   alpha %-6g observed %6.2f%% (%d)%s\n", a, 100*share, k, mark)
	}

	// 2. Per-feature flag rates.
	type cnt struct{ n, f01, f05 int }
	per := map[string]*cnt{}
	for _, r := range rows {
		if r.label == "cheater" || r.label == "suspicious" {
			continue
		}
		for _, f := range r.p.Features {
			if !f.Scored || f.P == nil {
				continue
			}
			c := per[f.Key]
			if c == nil {
				c = &cnt{}
				per[f.Key] = c
			}
			c.n++
			if *f.P <= 0.01 {
				c.f01++
			}
			if *f.P <= 0.05 {
				c.f05++
			}
		}
	}
	keys := make([]string, 0, len(per))
	for k := range per {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Println("\n2. Per-feature flag rates, same population (expect <= 1% at 0.01, <= 5% at 0.05):")
	for _, k := range keys {
		c := per[k]
		fmt.Printf("   %-20s n=%4d  p<=0.01 %5.1f%%  p<=0.05 %5.1f%%\n", k, c.n,
			100*float64(c.f01)/float64(c.n), 100*float64(c.f05)/float64(c.n))
	}

	// 3. Separation.
	var cheat, clean []float64
	var cheatLv, cleanLv = map[string]int{}, map[string]int{}
	for _, r := range rows {
		if r.p.PNull == nil {
			continue
		}
		switch r.label {
		case "cheater":
			cheat = append(cheat, *r.p.PNull)
			cheatLv[r.p.Level]++
		case "clean":
			clean = append(clean, *r.p.PNull)
			cleanLv[r.p.Level]++
		}
	}
	fmt.Printf("\n3. Separation: %d cheater-labelled vs %d clean-labelled player-matches with a p_null\n",
		len(cheat), len(clean))
	show := func(name string, lv map[string]int, n int) {
		flagged := lv["high"] + lv["elevated"]
		fmt.Printf("   %-7s elevated-or-high %d/%d", name, flagged, n)
		if n > 0 {
			fmt.Printf(" (%.0f%%)", 100*float64(flagged)/float64(n))
		}
		fmt.Printf(", high %d\n", lv["high"])
	}
	show("cheater", cheatLv, len(cheat))
	show("clean", cleanLv, len(clean))
	if len(cheat) > 0 && len(clean) > 0 {
		auc, se := aucLowerIsPositive(cheat, clean)
		fmt.Printf("   AUC of p_null (cheater ranked more suspicious): %.2f ± %.2f (1 SE)\n", auc, se)
	}
	if len(cheat) < minPerClass || len(clean) < minPerClass {
		fmt.Printf("\n   Too few labelled player-matches to support any claim (need >= %d per side).\n", minPerClass)
		fmt.Println("   A real validation set needs demos of known cheaters (e.g. accounts later VAC-banned)")
		fmt.Println("   imported and labelled, alongside a comparable number of known-clean player-matches.")
	}
	fmt.Println()
	fmt.Println(strings.Repeat("-", 72))
	fmt.Println("Evidence for review, never a verdict. Labels are only as good as whoever set them.")
}

// aucLowerIsPositive is the Mann-Whitney AUC for "a positive (cheater) has a
// SMALLER p_null than a negative", ties counted half, with the Hanley-McNeil
// standard error.
func aucLowerIsPositive(pos, neg []float64) (auc, se float64) {
	var s float64
	for _, a := range pos {
		for _, b := range neg {
			switch {
			case a < b:
				s++
			case a == b:
				s += 0.5
			}
		}
	}
	np, nn := float64(len(pos)), float64(len(neg))
	auc = s / (np * nn)
	q1 := auc / (2 - auc)
	q2 := 2 * auc * auc / (1 + auc)
	v := (auc*(1-auc) + (np-1)*(q1-auc*auc) + (nn-1)*(q2-auc*auc)) / (np * nn)
	return auc, math.Sqrt(math.Max(v, 0))
}
