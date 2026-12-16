package cliprecord

// How long a demo on disk actually is, read from its own CDemoFileInfo
// message - so a recording or a watch jump can be refused BEFORE CS2 is
// launched at a tick the file does not have.
//
// That is not hypothetical. Two different demos uploaded under one name used
// to overwrite each other, leaving the first match pointing at the second
// match's file. CS2 then loaded the wrong demo, seeked past its end, played
// out to the main menu, and the recorder closed the game and saved a clip
// with no frames - nothing on screen said why.
//
// A PBDEMS2 file starts "PBDEMS2\x00", then two little-endian int32s: the
// offset of the DEM_FileInfo frame, and that of the spawn groups. The frame
// is varint command, varint tick, varint size, then the message, snappy
// compressed when the command carries DEM_IsCompressed. Only field 2,
// playback_ticks, is read.

import (
	"encoding/binary"
	"errors"
	"io"
	"os"

	"github.com/golang/snappy"
)

const (
	demFileInfo     = 2
	demIsCompressed = 64
	// maxFileInfoSize bounds the read: a real CDemoFileInfo is a few hundred
	// bytes, so anything near this is a corrupt offset, not a message.
	maxFileInfoSize = 1 << 20
)

// DemoPlaybackTicks reports how many ticks the demo at path holds. ok is
// false whenever that cannot be read with certainty - not a PBDEMS2 file, a
// demo cut off before CS2 wrote its file info (the offset is then 0), or any
// read error - and the caller must then skip the check rather than refuse.
func DemoPlaybackTicks(path string) (ticks int, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var head [16]byte
	if _, err := io.ReadFull(f, head[:]); err != nil || string(head[:8]) != "PBDEMS2\x00" {
		return 0, false
	}
	off := int64(binary.LittleEndian.Uint32(head[8:12]))
	info, err := f.Stat()
	if err != nil || off < int64(len(head)) || off >= info.Size() {
		return 0, false
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return 0, false
	}
	r := &byteReader{r: f}
	cmd, err1 := binary.ReadUvarint(r)
	_, err2 := binary.ReadUvarint(r) // the frame's own tick
	size, err3 := binary.ReadUvarint(r)
	if err := errors.Join(err1, err2, err3); err != nil || cmd&^demIsCompressed != demFileInfo ||
		size == 0 || size > maxFileInfoSize {
		return 0, false
	}
	msg := make([]byte, size)
	if _, err := io.ReadFull(r, msg); err != nil {
		return 0, false
	}
	if cmd&demIsCompressed != 0 {
		if msg, err = snappy.Decode(nil, msg); err != nil {
			return 0, false
		}
	}
	return playbackTicksField(msg)
}

// playbackTicksField pulls CDemoFileInfo.playback_ticks (field 2, varint)
// out of the encoded message, skipping every other field by its wire type.
func playbackTicksField(msg []byte) (int, bool) {
	for len(msg) > 0 {
		key, n := binary.Uvarint(msg)
		if n <= 0 {
			return 0, false
		}
		msg = msg[n:]
		field, wire := key>>3, key&7
		switch wire {
		case 0: // varint
			v, n := binary.Uvarint(msg)
			if n <= 0 {
				return 0, false
			}
			if field == 2 {
				return int(int32(v)), int32(v) > 0
			}
			msg = msg[n:]
		case 1: // fixed64
			if len(msg) < 8 {
				return 0, false
			}
			msg = msg[8:]
		case 2: // length-delimited
			l, n := binary.Uvarint(msg)
			if n <= 0 || uint64(len(msg)-n) < l {
				return 0, false
			}
			msg = msg[n+int(l):]
		case 5: // fixed32
			if len(msg) < 4 {
				return 0, false
			}
			msg = msg[4:]
		default:
			return 0, false
		}
	}
	return 0, false
}

// byteReader gives a plain io.Reader the io.ByteReader binary.ReadUvarint
// needs. A demo's file info sits at the very end, so this reads a handful of
// bytes in total and needs no buffering.
type byteReader struct{ r io.Reader }

func (b *byteReader) ReadByte() (byte, error) {
	var one [1]byte
	_, err := io.ReadFull(b.r, one[:])
	return one[0], err
}

func (b *byteReader) Read(p []byte) (int, error) { return b.r.Read(p) }

// demoEndSlackTicks is how far past playback_ticks a tick may lie and still
// count as inside the demo. playback_ticks is not the last tick the parser
// sees: measured over 37 matches, two genuine ones have their final events
// 39 and 38 ticks beyond it. A demo swapped for another match misses by tens
// of thousands, so 5 s of slack loses nothing.
const demoEndSlackTicks = TickRate * 5

// DemoEndsBefore reports whether tick lies past the end of the demo at path:
// the CS2-side failure a recording or a jump cannot recover from. False
// whenever the length is unknown - an unreadable header must never block a
// demo that may well be fine.
func DemoEndsBefore(path string, tick int) (ticks int, past bool) {
	ticks, ok := DemoPlaybackTicks(path)
	return ticks, ok && tick > ticks+demoEndSlackTicks
}
