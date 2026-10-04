package main

import (
	"encoding/binary"
	"testing"
)

// voxelBlock encodes one log block the way the game does (see
// smokevoxels.go): u16 frame, u16 len, then 00 flags [seeds] [bricks] 00.
func voxelBlock(frame int, seeds [][3]int, bricks map[int]uint64) []byte {
	flags := byte(0)
	if len(seeds) > 0 {
		flags |= 1
	}
	if len(bricks) > 0 {
		flags |= 2
	}
	p := []byte{0, flags}
	if len(seeds) > 0 {
		p = append(p, byte(len(seeds)))
		for _, s := range seeds {
			p = append(p, byte(s[0]), byte(s[1]), byte(s[2]), 5, 0, 0, 0, 0)
		}
	}
	if len(bricks) > 0 {
		p = binary.LittleEndian.AppendUint16(p, uint16(len(bricks)))
		for idx, bits := range bricks {
			p = binary.LittleEndian.AppendUint16(p, uint16(idx))
			p = binary.LittleEndian.AppendUint64(p, bits)
		}
	}
	p = append(p, 0)
	out := binary.LittleEndian.AppendUint16(nil, uint16(frame))
	out = binary.LittleEndian.AppendUint16(out, uint16(len(p)))
	return append(out, p...)
}

// wallBrick is a brick whose voxels with local x == 3 are solid: a wall one
// voxel thick on the brick's +x face.
func wallBrick() uint64 {
	var bits uint64
	for y := range 4 {
		for z := range 4 {
			bits |= 1 << uint(morton3(3, y, z, 2))
		}
	}
	return bits
}

func TestMortonRoundTrip(t *testing.T) {
	for k := range 512 {
		x, y, z := demorton3(k, 3)
		if got := morton3(x, y, z, 3); got != k {
			t.Fatalf("morton3(demorton3(%d)) = %d", k, got)
		}
	}
	// The byte patterns that identified the layout: bits 0,2,4,6 (0x55) are
	// the x=0 half of a 2x2x2 cube, 0xCC the y=1 half, 0xF0 the z=1 half.
	for k := range 8 {
		x, y, z := demorton3(k, 1)
		if (0x55>>k&1 == 1) != (x == 0) || (0xCC>>k&1 == 1) != (y == 1) || (0xF0>>k&1 == 1) != (z == 1) {
			t.Fatalf("bit %d = (%d,%d,%d) breaks the half-plane masks", k, x, y, z)
		}
	}
}

func TestSmokeVoxelFootprintStopsAtAWall(t *testing.T) {
	b4 := morton3(4, 4, 4, 3) // voxels 16..19 on every axis
	b5 := morton3(5, 4, 4, 3) // voxels 20..23 in x, beyond the wall
	l := newSmokeVoxelLog()
	l.append(voxelBlock(0, [][3]int{{16, 16, 16}}, map[int]uint64{b4: wallBrick(), b5: 0}), 1000)
	fp := l.footprint(1000)
	if len(fp) == 0 || len(fp)%4 != 0 {
		t.Fatalf("footprint = %v", fp)
	}
	for i := 0; i < len(fp); i += 4 {
		dx := fp[i]
		if dx >= 3 { // x = 19 is the wall, 20+ is only reachable through it
			t.Fatalf("column dx=%d reached through a solid wall", dx)
		}
	}
	if fp[0] != 0 || fp[1] != 0 || fp[2] != 0 || fp[3] != 0 {
		t.Fatalf("first column should be the seed at dist 0: %v", fp[:4])
	}
}

func TestSmokeVoxelFootprintWrapsAroundAWall(t *testing.T) {
	// Wall brick at (4,4,4) with an open brick above it in y: the fill must
	// reach the far side (x 20..23) by going round, at a larger distance.
	l := newSmokeVoxelLog()
	l.append(voxelBlock(0, [][3]int{{16, 16, 16}}, map[int]uint64{
		morton3(4, 4, 4, 3): wallBrick(),
		morton3(4, 5, 4, 3): 0,
		morton3(5, 5, 4, 3): 0,
		morton3(5, 4, 4, 3): 0,
	}), 0)
	fp := l.footprint(0)
	far := -1
	for i := 0; i < len(fp); i += 4 {
		if fp[i] == 4 && fp[i+1] == 0 { // voxel (20,16): straight-line 4 away
			far = fp[i+2]
		}
	}
	if far <= 4 {
		t.Fatalf("far side dist = %d; want > 4 (geodesic, around the wall)", far)
	}
}

func TestSmokeVoxelLogSplitAcrossUpdatesAndArrivalTicks(t *testing.T) {
	b0 := morton3(4, 4, 4, 3)
	b1 := morton3(3, 4, 4, 3)
	stream := append(voxelBlock(0, [][3]int{{16, 16, 16}}, map[int]uint64{b0: 0}),
		voxelBlock(1, nil, map[int]uint64{b1: 0})...)
	l := newSmokeVoxelLog()
	cut := len(stream) - 5 // second block arrives in two pieces
	l.append(stream[:cut], 100)
	if _, ok := l.bricks[b1]; ok {
		t.Fatal("decoded a block before it was complete")
	}
	l.append(stream[cut:], 107)
	if l.arrive[b0] != 100 || l.arrive[b1] != 107 {
		t.Fatalf("arrive = %v", l.arrive)
	}
	fp := l.footprint(100)
	for i := 0; i < len(fp); i += 4 {
		want := 0
		if fp[i] < 0 { // x 12..15 lives in the brick that came later
			want = 7
		}
		if fp[i+3] != want {
			t.Fatalf("column dx=%d arrive=%d want %d", fp[i], fp[i+3], want)
		}
	}
}

func TestSmokeVoxelFootprintNilWithoutData(t *testing.T) {
	if fp := newSmokeVoxelLog().footprint(0); fp != nil {
		t.Fatalf("footprint = %v", fp)
	}
}

func TestTrackFireCells(t *testing.T) {
	s := &smokeState{cellIdx: map[int64]int{}, cellLit: map[int64]bool{}}
	a, b := [2]float64{0, 0}, [2]float64{100, 0}
	s.trackFireCells([][2]float64{a}, 10)
	s.trackFireCells([][2]float64{a, b}, 11)
	s.trackFireCells([][2]float64{b}, 20) // a goes out (a smoke landed on it)
	if len(s.cells) != 2 || s.cells[0].Tick != 10 || s.cells[1].Tick != 11 {
		t.Fatalf("cells = %+v", s.cells)
	}
	if s.cells[0].End == nil || *s.cells[0].End != 20 || s.cells[1].End != nil {
		t.Fatalf("after a goes out: %+v %+v", s.cells[0], s.cells[1])
	}
	s.trackFireCells([][2]float64{a, b}, 30) // a re-ignites: keeps tick 10, loses End
	if s.cells[0].Tick != 10 || s.cells[0].End != nil {
		t.Fatalf("after relight: %+v", s.cells[0])
	}
	s.trackFireCells(nil, 40)
	if *s.cells[0].End != 40 || *s.cells[1].End != 40 {
		t.Fatalf("after all out: %+v", s.cells)
	}
}

func TestFizzleTracker(t *testing.T) {
	var f fizzleTracker
	f.destroyed(Fizzle{Tick: 100, ThrowerName: "a"}) // ignites just after
	f.ignite("a", 101)
	f.ignite("b", 200) // ignites just before its destroy
	f.destroyed(Fizzle{Tick: 205, ThrowerName: "b"})
	f.destroyed(Fizzle{Tick: 300, ThrowerName: "c"}) // never ignites
	f.ignite("a", 1000)
	f.destroyed(Fizzle{Tick: 500, ThrowerName: "a"}) // a's next throw, far from any ignition
	if len(f.rows) != 2 || f.rows[0].ThrowerName != "c" || f.rows[1].Tick != 500 {
		t.Fatalf("fizzles = %+v", f.rows)
	}
}
