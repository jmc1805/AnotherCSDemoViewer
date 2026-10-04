package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// synthCollector builds a deterministic collector with enough shape to drive
// the chunk writer: several rounds of ticks, ten players, moving positions and
// changing state, so the delta streams are exercised rather than being all
// zeroes.
func synthCollector(rounds, ticksPerRound int) *collector {
	rng := rand.New(rand.NewSource(1))
	c := &collector{
		tickData: map[int][]PlayerTick{},
		steamIDs: map[string]uint64{},
	}
	names := make([]string, 10)
	for i := range names {
		names[i] = fmt.Sprintf("player_%02d", i)
		c.steamIDs[names[i]] = 76561190000000000 + uint64(i)
	}
	weapons := []string{"weapon_ak47", "weapon_m4a1", "weapon_awp", "weapon_glock", "weapon_knife"}

	tick := 100
	for r := 1; r <= rounds; r++ {
		start := tick
		endTick := start + ticksPerRound - 1
		c.rounds = append(c.rounds, &roundState{num: r, start: start, end: &endTick})
		for t := 0; t < ticksPerRound; t++ {
			row := make([]PlayerTick, 0, len(names))
			for i, n := range names {
				side := "ct"
				if i >= 5 {
					side = "t"
				}
				row = append(row, PlayerTick{
					Tick: tick, Name: n, Side: side,
					X:            float64(rng.Intn(4000) - 2000),
					Y:            float64(rng.Intn(4000) - 2000),
					Z:            float64(rng.Intn(300)),
					Health:       rng.Intn(101),
					Yaw:          rng.Float64() * 360,
					Pitch:        rng.Float64()*180 - 90,
					EyeZ:         float64(rng.Intn(300)) + 64,
					Inventory:    []string{weapons[i%len(weapons)]},
					HasC4:        i == 7,
					ActiveWeapon: weapons[rng.Intn(len(weapons))],
					RoundNum:     r,
					Money:        rng.Intn(16000),
					Armor:        rng.Intn(101),
					Helmet:       rng.Intn(2) == 0,
					DefuseKit:    i < 2,
				})
			}
			c.tickData[tick] = row
			tick++
		}
	}
	return c
}

// hashDir is every file in dir, by name, as a sha256 hex digest.
func hashDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		sum := sha256.Sum256(raw)
		out[e.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

// writeChunksSerial is what writeChunkPlans replaced: the plans written one at
// a time, in index order. It is the oracle for the parallel writer.
func writeChunksSerial(c *collector, plans []chunkPlan) error {
	for _, p := range plans {
		if err := writeOneChunkV2(c, p.ticks, p.filename); err != nil {
			return fmt.Errorf("v2 chunk %d: %w", p.idx, err)
		}
	}
	return nil
}

// TestParallelChunkWritingIsByteIdenticalToSerial is the whole safety argument
// for running the chunk phase on every core.
//
// It cannot be checked by re-running the parser, because the parser is NOT
// deterministic across runs and never was: demoinfocs' Participants().Playing()
// iterates a freshly-built map, so the per-tick player order - and therefore
// the chunk slot table and every delta stream - is randomized per run. That is
// pre-existing and unrelated to this change. What IS this change's business is
// that for ONE collector state, writing the chunks concurrently produces the
// same bytes as writing them one at a time, which is exactly what this asserts.
func TestParallelChunkWritingIsByteIdenticalToSerial(t *testing.T) {
	c := synthCollector(24, 700)

	plan := func(dir string) []chunkPlan {
		var plans []chunkPlan
		ticks := make([]int, 0, len(c.tickData))
		for tk := range c.tickData {
			ticks = append(ticks, tk)
		}
		sort.Ints(ticks)
		byRound := map[int][]int{}
		var order []int
		for _, tk := range ticks {
			rn := c.roundForTick(tk)
			if rn == 0 {
				continue
			}
			if _, ok := byRound[rn]; !ok {
				order = append(order, rn)
			}
			byRound[rn] = append(byRound[rn], tk)
		}
		sort.Ints(order)
		idx := 0
		for i := 0; i < len(order); i += roundsPerChunk {
			end := i + roundsPerChunk
			if end > len(order) {
				end = len(order)
			}
			var ct []int
			for _, rn := range order[i:end] {
				ct = append(ct, byRound[rn]...)
			}
			sort.Ints(ct)
			if len(ct) == 0 {
				continue
			}
			plans = append(plans, chunkPlan{
				idx:      idx,
				filename: filepath.Join(dir, fmt.Sprintf("ticks_chunk_%03d.bin.br", idx)),
				ticks:    ct,
			})
			idx++
		}
		return plans
	}

	serialDir := t.TempDir()
	if err := writeChunksSerial(c, plan(serialDir)); err != nil {
		t.Fatalf("serial write: %v", err)
	}
	serial := hashDir(t, serialDir)
	if len(serial) < 2 {
		t.Fatalf("expected several chunks, got %d - the fixture is too small to prove anything", len(serial))
	}

	// Repeat the parallel run: a scheduling-dependent bug is intermittent by
	// nature, and one pass can pass with the bug present.
	for attempt := 0; attempt < 5; attempt++ {
		parDir := t.TempDir()
		if err := writeChunkPlans(c, plan(parDir)); err != nil {
			t.Fatalf("attempt %d: parallel write: %v", attempt, err)
		}
		got := hashDir(t, parDir)
		if len(got) != len(serial) {
			t.Fatalf("attempt %d: wrote %d chunks, serial wrote %d", attempt, len(got), len(serial))
		}
		for name, want := range serial {
			if got[name] != want {
				t.Errorf("attempt %d: %s differs\n serial   %s\n parallel %s",
					attempt, name, want, got[name])
			}
		}
	}
}

// TestChunkProgressIsMonotonic - internal/webserver's setProgress takes a max,
// so a fraction that went backwards would silently stick the bar rather than
// showing an error. Chunks finish out of order, so the counter is what has to
// be monotonic, not the chunk index.
func TestChunkProgressIsMonotonic(t *testing.T) {
	c := synthCollector(24, 400)
	dir := t.TempDir()

	var plans []chunkPlan
	ticks := make([]int, 0, len(c.tickData))
	for tk := range c.tickData {
		ticks = append(ticks, tk)
	}
	sort.Ints(ticks)
	for i := 0; i < len(ticks); i += 1000 {
		end := i + 1000
		if end > len(ticks) {
			end = len(ticks)
		}
		plans = append(plans, chunkPlan{
			idx:      len(plans),
			filename: filepath.Join(dir, fmt.Sprintf("ticks_chunk_%03d.bin.br", len(plans))),
			ticks:    ticks[i:end],
		})
	}
	if len(plans) < 4 {
		t.Fatalf("need several chunks to race, got %d", len(plans))
	}

	lines := captureStdout(t, func() {
		if err := writeChunkPlans(c, plans); err != nil {
			t.Fatalf("parallel write: %v", err)
		}
	})

	last := -1.0
	seen := 0
	for _, line := range lines {
		var stage string
		var frac float64
		if _, err := fmt.Sscanf(line, "PROGRESS %s %f", &stage, &frac); err != nil {
			continue
		}
		if stage != "chunks" {
			continue
		}
		seen++
		if frac < last {
			t.Errorf("progress went backwards: %.4f after %.4f", frac, last)
		}
		last = frac
	}
	if seen != len(plans) {
		t.Errorf("saw %d progress lines, want one per chunk (%d)", seen, len(plans))
	}
	if last < 0.999 {
		t.Errorf("final fraction %.4f, want 1.0", last)
	}
}

// captureStdout collects the lines reportProgress writes while f runs.
func captureStdout(t *testing.T, f func()) []string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w

	var buf strings.Builder
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		chunk := make([]byte, 4096)
		for {
			n, err := r.Read(chunk)
			if n > 0 {
				buf.Write(chunk[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	f()
	os.Stdout = old
	_ = w.Close()
	wg.Wait()
	_ = r.Close()
	return strings.Split(buf.String(), "\n")
}
