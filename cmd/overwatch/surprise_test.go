package main

import (
	"math"
	"testing"
)

func TestSurpriseBits(t *testing.T) {
	if b := surpriseBits(0.5); math.Abs(b-1) > 1e-12 {
		t.Fatalf("a hit at p=0.5 is %v bits, want 1", b)
	}
	if b := surpriseBits(0.125); math.Abs(b-3) > 1e-12 {
		t.Fatalf("a hit at p=1/8 is %v bits, want 3", b)
	}
}

func TestSurprisePShrinksAndFloors(t *testing.T) {
	// An empty sample says nothing of its own: it is the match-wide rate.
	if p := surpriseP(0, 0, 0.04); math.Abs(p-0.04) > 1e-12 {
		t.Fatalf("empty sample p = %v, want the match rate 0.04", p)
	}
	// 0 hits out of 2 placebos is not "never": shrinkage keeps p above 0.
	if p := surpriseP(0, 2, 0.04); p <= 0 || p >= 0.04 {
		t.Fatalf("0/2 sample p = %v, want in (0, 0.04)", p)
	}
	// A large sample dominates its prior.
	if p := surpriseP(50, 100, 0.04); math.Abs(p-(50+5*0.04)/105) > 1e-12 {
		t.Fatalf("50/100 sample p = %v", p)
	}
	// The floor caps a single hit's information.
	if b := surpriseBits(surpriseP(0, 1000, 0)); b > -math.Log2(surpriseMinP)+1e-9 {
		t.Fatalf("floored hit is %v bits, want <= %v", b, -math.Log2(surpriseMinP))
	}
}

// A player whose hits arrive at exactly the map-knowledge rate collects, in
// expectation, exactly the expected bits: Obs/Exp = 1.
func TestSurpriseRatioIsOneAtTheMapKnowledgeRate(t *testing.T) {
	var s OWSurpriseSums
	for _, p := range []float64{0.5, 0.1, 0.02} {
		b := surpriseBits(p)
		// 1000 frames at rate p: 1000*p hits.
		hits := int(1000 * p)
		for i := 0; i < 1000; i++ {
			s.add(1, i < hits, p, b)
		}
	}
	if r := s.Obs / s.Exp; math.Abs(r-1) > 1e-9 {
		t.Fatalf("Obs/Exp = %v, want 1", r)
	}
	// Hitting only the rare spots - what a wallhack does - at the SAME overall
	// rate map knowledge predicts. The plain rate ratio (what
	// occl_placebo_ratio measures) cannot see it; the bits can.
	var w OWSurpriseSums
	hits, expHits := 0.0, 0.0
	for i := 0; i < 1000; i++ {
		w.add(1, false, 0.5, surpriseBits(0.5))
		w.add(1, i < 500, 0.02, surpriseBits(0.02))
		expHits += 0.5 + 0.02
		if i < 500 {
			hits++
		}
	}
	if r := hits / expHits; r > 1 {
		t.Fatalf("rate ratio = %v, the case is meant to sit at or below 1", r)
	}
	if r := w.Obs / w.Exp; r < 4 {
		t.Fatalf("rare-spot hits Obs/Exp = %v, want well above 1", r)
	}
}

// computeSurprise end to end on a hand-built extractor: the per-sample p comes
// from that sample's placebo sums, uninformedness weights each frame, and a
// streak's bits are a mean per sampled frame, not a sum.
func TestComputeSurpriseBooksPlayerRoundAndStreak(t *testing.T) {
	c := newExtractor(nil)
	const obs = uint64(7)
	c.info[obs] = &OWInfo{Placebo: OWInfoSums{Track: 10, Total: 100}} // pBar = 0.1
	c.infoRounds[[2]uint64{obs, 1}] = &OWInfo{Round: 1}
	st := &occStreakState{observer: obs, momentIdx: 0}
	c.occMoments[obs] = []OWOccStreak{{EnemyID: "9"}}
	dropped := &occStreakState{observer: obs, momentIdx: -1}

	perSample := map[[3]uint64]OWInfoSums{
		{obs, 0, 0}: {Track: 0, Total: 95}, // p = (0 + 0.5)/100 = 0.005
	}
	c.realSamples = []realSample{
		{obs: obs, round: 1, ri: 0, k: 0, w: 1, tracking: true, streak: st},
		{obs: obs, round: 1, ri: 0, k: 1, w: 0.5, tracking: true, streak: st},    // empty sample: p = pBar
		{obs: obs, round: 1, ri: 0, k: 2, w: 1, tracking: true, streak: dropped}, // not a listed moment
	}
	c.computeSurprise(perSample)

	b0, b1 := surpriseBits(0.005), surpriseBits(0.1)
	got := c.info[obs].Surprise
	wantObs := b0 + 0.5*b1 + b1
	if math.Abs(got.Obs-wantObs) > 1e-9 || math.Abs(got.W-2.5) > 1e-12 {
		t.Fatalf("player sums = %+v, want obs %v, w 2.5", got, wantObs)
	}
	if rb := c.infoRounds[[2]uint64{obs, 1}].Surprise; rb != got {
		t.Fatalf("round sums %+v != player sums %+v", rb, got)
	}
	bits := c.occMoments[obs][0].Bits
	if bits == nil || math.Abs(*bits-r2((b0+0.5*b1)/2)) > 1e-9 {
		t.Fatalf("streak bits = %v, want mean %v", bits, r2((b0+0.5*b1)/2))
	}

	// No placebo enemies at all: no prior, nothing booked.
	c2 := newExtractor(nil)
	c2.info[obs] = &OWInfo{}
	c2.realSamples = []realSample{{obs: obs, round: 1, w: 1, tracking: true}}
	c2.computeSurprise(nil)
	if c2.info[obs].Surprise != (OWSurpriseSums{}) {
		t.Fatalf("booked surprise without a placebo prior: %+v", c2.info[obs].Surprise)
	}
}
