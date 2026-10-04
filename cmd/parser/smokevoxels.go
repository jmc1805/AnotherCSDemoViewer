package main

// smokevoxels.go - decodes the voxel stream CS2 networks on every smoke
// grenade projectile (CSmokeGrenadeProjectile.m_VoxelFrameData) into the 2D
// footprint the viewer draws. Reverse-engineered 2026-09-18 from this repo's
// corpus; nothing public documents it. What was established:
//
//   - The vector is an APPEND-ONLY LOG. Each network update (m_nVoxelUpdate,
//     roughly every 7 ticks) appends blocks; earlier bytes never change (201
//     of 201 consecutive updates were prefix extensions).
//   - Block:   u16 frame | u16 payloadLen | payload            (little endian)
//   - Payload: u8 0 | u8 flags | [flags&1: u8 n, n × 8-byte seed]
//                               | [flags&2: u16 n, n × (u16 brick, u64 bits)]
//                               | u8 0
//     A seed is (x, y, z, 5, 0, 0, 0, 0): the voxel the fill starts from.
//   - The grid is 32³ voxels of 16 world units, anchored on
//     m_vSmokeDetonationPos: voxel k spans [det + (k-16)*16, det + (k-15)*16).
//     Measured: the solid floor sits at z = 15 directly under the detonation
//     in 55 of 56 smokes, and at 16u the decoded walls land on the radar's
//     walls (8/12/20 do not).
//   - A brick is 4×4×4 voxels; the brick index and the bit inside it are
//     both 3D Morton (Z-order) codes - x in bit 0, y in bit 1, z in bit 2.
//     The byte histogram gave it away: 0x55/0xCC/0xF0 are the x/y/z half
//     planes of a 2×2×2 cube.
//   - A set bit is SOLID WORLD GEOMETRY, not smoke. The server streams the
//     collision voxels the smoke's flood fill has reached (air-only bricks
//     included), and the client simulates the fill itself. Seeds are never
//     solid.
//
// So the footprint is reconstructed the way the game builds it: a 6-connected
// flood fill from the seeds through air, confined to the bricks the server
// sent. Each column carries its fill distance and the tick its brick arrived.
// Measured over 81 smokes, distances 0-9 arrive within ~2 s (the bloom),
// while 10+ arrive at 20-22 s, the dissipation drift after the 18 s the
// viewer shows.

const (
	smokeVoxelGrid   = 32 // voxels per axis
	smokeVoxelCenter = 16 // grid index of the detonation point
)

type smokeVoxelLog struct {
	buf      []byte
	parsed   int            // bytes of buf already decoded
	seeds    [][3]int       // flood-fill start voxels
	bricks   map[int]uint64 // Morton brick index -> solid bits
	arrive   map[int]int    // brick index -> tick it first arrived
	lastUpd  int            // m_nVoxelUpdate seen last
	haveData bool
}

func newSmokeVoxelLog() *smokeVoxelLog {
	return &smokeVoxelLog{bricks: map[int]uint64{}, arrive: map[int]int{}, lastUpd: -1}
}

// append adds the bytes the entity grew by since the last call and decodes
// every complete block. A block cut off by the current size is kept for the
// next call, not dropped.
func (l *smokeVoxelLog) append(data []byte, tick int) {
	l.buf = append(l.buf, data...)
	for {
		rest := l.buf[l.parsed:]
		if len(rest) < 4 {
			return
		}
		n := int(rest[2]) | int(rest[3])<<8
		if len(rest) < 4+n {
			return
		}
		l.decodePayload(rest[4:4+n], tick)
		l.parsed += 4 + n
	}
}

func (l *smokeVoxelLog) decodePayload(p []byte, tick int) {
	if len(p) < 2 {
		return
	}
	flags, o := p[1], 2
	if flags&1 != 0 {
		if o >= len(p) {
			return
		}
		n := int(p[o])
		o++
		for i := 0; i < n && o+8 <= len(p); i++ {
			l.seeds = append(l.seeds, [3]int{int(p[o]), int(p[o+1]), int(p[o+2])})
			o += 8
		}
	}
	if flags&2 != 0 {
		if o+2 > len(p) {
			return
		}
		n := int(p[o]) | int(p[o+1])<<8
		o += 2
		for i := 0; i < n && o+10 <= len(p); i++ {
			idx := int(p[o]) | int(p[o+1])<<8
			var bits uint64
			for b := 0; b < 8; b++ {
				bits |= uint64(p[o+2+b]) << (8 * b)
			}
			l.bricks[idx] = bits
			if _, ok := l.arrive[idx]; !ok {
				l.arrive[idx] = tick
			}
			l.haveData = true
			o += 10
		}
	}
}

// demorton3 splits a 3D Morton code into its x, y, z (nbits bits each).
func demorton3(k, nbits int) (x, y, z int) {
	for i := 0; i < nbits; i++ {
		x |= (k >> (3 * i) & 1) << i
		y |= (k >> (3*i + 1) & 1) << i
		z |= (k >> (3*i + 2) & 1) << i
	}
	return
}

func morton3(x, y, z, nbits int) int {
	k := 0
	for i := 0; i < nbits; i++ {
		k |= (x>>i&1)<<(3*i) | (y>>i&1)<<(3*i+1) | (z>>i&1)<<(3*i+2)
	}
	return k
}

// voxelState: 0 = unknown (no brick sent), 1 = air, 2 = solid.
func (l *smokeVoxelLog) voxelState(x, y, z int) int {
	if x < 0 || y < 0 || z < 0 || x >= smokeVoxelGrid || y >= smokeVoxelGrid || z >= smokeVoxelGrid {
		return 0
	}
	bits, ok := l.bricks[morton3(x/4, y/4, z/4, 3)]
	if !ok {
		return 0
	}
	if bits>>uint(morton3(x%4, y%4, z%4, 2))&1 != 0 {
		return 2
	}
	return 1
}

// footprint flood-fills from the seeds through known air and returns one
// quad per reached grid column, flat: [dx, dy, dist, arriveDt, ...], where
// dx/dy are voxel offsets from the detonation column (-16..15), dist the
// smallest fill distance in that column and arriveDt the ticks after
// startTick at which that voxel's brick arrived (never negative). Nil when
// nothing was decoded.
func (l *smokeVoxelLog) footprint(startTick int) []int {
	if !l.haveData || len(l.seeds) == 0 {
		return nil
	}
	type col struct{ dist, arrive int }
	const g = smokeVoxelGrid
	dist := make(map[int]int)
	key := func(x, y, z int) int { return (z*g+y)*g + x }
	var queue [][3]int
	for _, s := range l.seeds {
		if l.voxelState(s[0], s[1], s[2]) != 1 {
			continue
		}
		k := key(s[0], s[1], s[2])
		if _, seen := dist[k]; !seen {
			dist[k] = 0
			queue = append(queue, s)
		}
	}
	cols := map[[2]int]col{}
	order := [][2]int{}
	for i := 0; i < len(queue); i++ {
		v := queue[i]
		d := dist[key(v[0], v[1], v[2])]
		arr := l.arrive[morton3(v[0]/4, v[1]/4, v[2]/4, 3)] - startTick
		if arr < 0 {
			arr = 0
		}
		c := [2]int{v[0], v[1]}
		if prev, ok := cols[c]; !ok {
			cols[c] = col{d, arr}
			order = append(order, c)
		} else if d < prev.dist {
			cols[c] = col{d, arr}
		}
		for _, n := range [6][3]int{
			{v[0] + 1, v[1], v[2]}, {v[0] - 1, v[1], v[2]},
			{v[0], v[1] + 1, v[2]}, {v[0], v[1] - 1, v[2]},
			{v[0], v[1], v[2] + 1}, {v[0], v[1], v[2] - 1},
		} {
			if l.voxelState(n[0], n[1], n[2]) != 1 {
				continue
			}
			k := key(n[0], n[1], n[2])
			if _, seen := dist[k]; seen {
				continue
			}
			dist[k] = d + 1
			queue = append(queue, n)
		}
	}
	out := make([]int, 0, 4*len(order))
	for _, c := range order { // BFS order: nearest columns first
		v := cols[c]
		out = append(out, c[0]-smokeVoxelCenter, c[1]-smokeVoxelCenter, v.dist, v.arrive)
	}
	return out
}

// anyToInt reads a networked integer whose concrete Go type varies by field.
func anyToInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case uint8:
		return int(n)
	case uint16:
		return int(n)
	case uint32:
		return int(n)
	case uint64:
		return int(n)
	}
	return 0
}

// fizzleWindow is how far apart (ticks) a fire grenade's projectile destroy
// and its thrower's InfernoStart may be and still count as one throw.
const fizzleWindow = 64

// fizzleTracker pairs molotov/incendiary projectile destroys with inferno
// starts; a destroy nothing ignited within fizzleWindow is a fizzle. Measured
// on the corpus 2026-09-18: a molotov destroyed inside an active smoke fires
// no InfernoStart at all (1-6 per match), so there is no event to hang it on
// but the projectile's own destruction. Either event may come first.
type fizzleTracker struct {
	rows    []Fizzle       // destroys not (yet) matched to an ignition
	lastLit map[string]int // thrower -> tick of their last InfernoStart
}

func (f *fizzleTracker) destroyed(z Fizzle) {
	if t, ok := f.lastLit[z.ThrowerName]; ok && abs(z.Tick-t) <= fizzleWindow {
		return
	}
	f.rows = append(f.rows, z)
}

func (f *fizzleTracker) ignite(thrower string, tick int) {
	if f.lastLit == nil {
		f.lastLit = map[string]int{}
	}
	f.lastLit[thrower] = tick
	for i := len(f.rows) - 1; i >= 0; i-- {
		if r := f.rows[i]; r.ThrowerName == thrower && abs(r.Tick-tick) <= fizzleWindow {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return
		}
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
