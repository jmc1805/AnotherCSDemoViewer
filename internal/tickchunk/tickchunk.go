// Package tickchunk reads player positions out of the v2 binary tick chunks
// (data/chunks/<stem>/ticks_chunk_NNN.bin.br) on the server.
//
// The browser has its own decoder (static/decoder.js); this one gives the
// server where each player stood over time, which events alone don't say.
// The zone-visit moments and the smoke effect (internal/analysis/moments)
// are built from what this returns.
//
// The format spec is the header comment of cmd/parser/chunks_v2.go; this
// reader follows static/decoder.js and reads only the position snapshot
// part: header, player table, snapshot ticks + presence, then the per-field
// streams - posX/posY/posZ, yaw (32 Hz) and flags decoded, the fixed-width
// ones in between skipped by width. The full-rate angle streams after them
// are not read at all.
package tickchunk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"sort"

	"github.com/andybalholm/brotli"
)

// Flag bits of the per-record flags stream (cmd/parser/chunks_v2.go).
const (
	flagAlive = 1 << 0
	flagSideT = 1 << 5
)

// Sample is one player's position snapshot (~32 Hz).
type Sample struct {
	Tick  int
	X     float64
	Y     float64
	Z     float64
	Yaw   float64 // view direction, degrees [0, 360) - the game's own yaw (0 = +X, 90 = +Y)
	Alive bool
	SideT bool // the record's own side - survives a halftime swap inside one chunk
}

// Chunk is the decoded position part of one chunk file.
type Chunk struct {
	TickStart, TickEnd int
	Players            []string // slot -> name
	// Samples per player name, in tick order.
	Samples map[string][]Sample
}

type reader struct {
	b   []byte
	off int
	err error
}

func (r *reader) need(n int) bool {
	if r.err != nil {
		return false
	}
	if r.off+n > len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return false
	}
	return true
}

func (r *reader) u8() uint8 {
	if !r.need(1) {
		return 0
	}
	v := r.b[r.off]
	r.off++
	return v
}

func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := binary.LittleEndian.Uint16(r.b[r.off:])
	r.off += 2
	return v
}

func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := binary.LittleEndian.Uint32(r.b[r.off:])
	r.off += 4
	return v
}

func (r *reader) f32() float64 {
	return float64(math.Float32frombits(r.u32()))
}

func (r *reader) skip(n int) {
	if r.need(n) {
		r.off += n
	}
}

func (r *reader) str(n int) string {
	if !r.need(n) {
		return ""
	}
	s := string(r.b[r.off : r.off+n])
	r.off += n
	return s
}

// slotsOf lists the present slots of a presence mask, lowest first - the
// order the writer emits records in (and decoder.js reads them in).
func slotsOf(mask uint32, out []int) []int {
	out = out[:0]
	for mask != 0 {
		s := bits.TrailingZeros32(mask)
		out = append(out, s)
		mask &= mask - 1
	}
	return out
}

// read16 reconstructs one delta-encoded u16 stream: per slot, the first
// value is absolute, every later one a mod-2^16 delta from that slot's
// previous value.
func (r *reader) read16(masks []uint32, total int) []uint16 {
	out := make([]uint16, 0, total)
	var last [32]uint16
	var seen [32]bool
	var slots []int
	for _, m := range masks {
		slots = slotsOf(m, slots)
		for _, s := range slots {
			raw := r.u16()
			v := raw
			if seen[s] {
				v = last[s] + raw
			}
			seen[s], last[s] = true, v
			out = append(out, v)
		}
	}
	return out
}

// Decode reads the position part of one decompressed chunk.
func Decode(raw []byte) (*Chunk, error) {
	r := &reader{b: raw}
	if r.str(4) != "CS2V" {
		return nil, errors.New("tickchunk: bad magic")
	}
	if v := r.u8(); v != 2 {
		return nil, fmt.Errorf("tickchunk: unsupported chunk version %d", v)
	}
	r.u8() // posStep
	playerCount := int(r.u8())
	weaponCount := int(r.u8())
	tickStart, tickEnd := int(r.u32()), int(r.u32())
	snapCount := int(r.u32())
	r.u32() // angCount - the angle streams are not read
	minX, minY, minZ := r.f32(), r.f32(), r.f32()
	maxX, maxY, maxZ := r.f32(), r.f32(), r.f32()

	players := make([]string, playerCount)
	for i := range players {
		r.skip(8) // steamID
		r.u8()    // table side - flags bit5 is authoritative per record
		players[i] = r.str(int(r.u8()))
	}
	for range weaponCount {
		r.skip(int(r.u8()))
	}
	if r.err != nil {
		return nil, fmt.Errorf("tickchunk: header: %w", r.err)
	}

	ticks := make([]int, snapCount)
	t := 0
	for i := range ticks {
		d := int(r.u32())
		if i == 0 {
			t = d
		} else {
			t += d
		}
		ticks[i] = t
	}
	masks := make([]uint32, snapCount)
	total := 0
	for i := range masks {
		masks[i] = r.u32()
		total += bits.OnesCount32(masks[i])
	}
	if r.err != nil {
		return nil, fmt.Errorf("tickchunk: snapshots: %w", r.err)
	}

	posX := r.read16(masks, total)
	posY := r.read16(masks, total)
	posZ := r.read16(masks, total)
	r.skip(total * 2) // eyeZ
	yaw := r.read16(masks, total)
	// pitch velX velY velZ (u16), health armor (u8), money (u16)
	r.skip(total * (4*2 + 2*1 + 2))
	flags := r.read16(masks, total)
	if r.err != nil {
		return nil, fmt.Errorf("tickchunk: streams: %w", r.err)
	}

	dq := func(q uint16, lo, hi float64) float64 { return lo + float64(q)/65535*(hi-lo) }
	out := &Chunk{TickStart: tickStart, TickEnd: tickEnd, Players: players, Samples: map[string][]Sample{}}
	rec := 0
	var slots []int
	for si, m := range masks {
		slots = slotsOf(m, slots)
		for _, s := range slots {
			if s < len(players) {
				name := players[s]
				f := flags[rec]
				out.Samples[name] = append(out.Samples[name], Sample{
					Tick: ticks[si],
					X:    dq(posX[rec], minX, maxX), Y: dq(posY[rec], minY, maxY), Z: dq(posZ[rec], minZ, maxZ),
					Yaw:   float64(yaw[rec]) / 65536 * 360,
					Alive: f&flagAlive != 0, SideT: f&flagSideT != 0,
				})
			}
			rec++
		}
	}
	return out, nil
}

// LoadDir decodes every ticks_chunk_*.bin.br in dir (in order) and merges
// each player's samples across chunks. A missing dir - an old parse that
// wrote JSON tick chunks, or a match with no chunks at all - is (nil, nil):
// no positions is an ordinary state, not an error.
func LoadDir(dir string) (map[string][]Sample, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "ticks_chunk_*.bin.br"))
	if err != nil || len(matches) == 0 {
		return nil, nil
	}
	sort.Strings(matches)
	out := map[string][]Sample{}
	for _, p := range matches {
		comp, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(brotli.NewReader(bytes.NewReader(comp)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		c, err := Decode(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		for name, ss := range c.Samples {
			out[name] = append(out[name], ss...)
		}
	}
	for name, ss := range out {
		if !sort.SliceIsSorted(ss, func(i, j int) bool { return ss[i].Tick < ss[j].Tick }) {
			sort.SliceStable(ss, func(i, j int) bool { return ss[i].Tick < ss[j].Tick })
		}
		out[name] = ss
	}
	return out, nil
}
