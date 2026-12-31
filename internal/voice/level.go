package voice

import (
	"encoding/binary"
	"io"
	"math"
	"os"
)

const (
	maxWAVHeaderScan   = 64 * 1024
	maxLevelChunkBytes = 32 * 1024
	levelFloorDB       = -50.0
	levelCeilDB        = -8.0
)

// PCM16Level computes a normalized [0, 1] perceptual VU level from little-endian
// signed 16-bit PCM bytes using a -50..-8 dBFS logarithmic scale.
func PCM16Level(pcm []byte) float64 {
	n := len(pcm) &^ 1
	if n == 0 {
		return 0
	}
	var sumSq float64
	for i := 0; i < n; i += 2 {
		s := float64(int16(binary.LittleEndian.Uint16(pcm[i : i+2])))
		sumSq += s * s
	}
	rms := math.Sqrt(sumSq/float64(n/2)) / 32768.0
	if rms <= 0 {
		return 0
	}
	db := 20 * math.Log10(rms)
	if db <= levelFloorDB {
		return 0
	}
	if db >= levelCeilDB {
		return 1
	}
	return (db - levelFloorDB) / (levelCeilDB - levelFloorDB)
}

// findWAVDataStart parses RIFF/WAVE subchunks (including ffmpeg's LIST/INFO
// metadata chunks) and returns the byte offset where the "data" payload begins.
func findWAVDataStart(f *os.File, size int64) (int64, bool) {
	if size < 12 {
		return 0, false
	}
	scanLen := min(size, maxWAVHeaderScan)
	hdr := make([]byte, scanLen)
	n, err := f.ReadAt(hdr, 0)
	if err != nil && err != io.EOF {
		return 0, false
	}
	hdr = hdr[:n]
	if len(hdr) < 12 || string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return 0, false
	}
	pos := int64(12)
	for pos+8 <= int64(len(hdr)) {
		id := string(hdr[pos : pos+4])
		chunkSize := int64(binary.LittleEndian.Uint32(hdr[pos+4 : pos+8]))
		if id == "data" {
			return pos + 8, true
		}
		// RIFF subchunks are word-aligned (padded by 1 byte when chunkSize is odd).
		next := pos + 8 + chunkSize + (chunkSize & 1)
		if next <= pos || next > int64(len(hdr)) {
			return 0, false
		}
		pos = next
	}
	return 0, false
}

func readWAVTailLevel(path string, dataStart, offset *int64) LevelSample {
	f, err := os.Open(path)
	if err != nil {
		return LevelSample{}
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return LevelSample{}
	}
	size := info.Size()
	if *dataStart <= 0 {
		ds, ok := findWAVDataStart(f, size)
		if !ok {
			return LevelSample{}
		}
		*dataStart = ds
		if *offset < ds {
			*offset = ds
		}
	}
	ds := *dataStart
	start := max(*offset, ds)
	if size < start+2 {
		return LevelSample{}
	}
	if size-start > maxLevelChunkBytes {
		raw := size - maxLevelChunkBytes
		if raw <= ds {
			start = ds
		} else {
			start = ds + ((raw - ds) &^ 1)
		}
	}
	toRead := (size - start) &^ 1
	if toRead < 2 {
		return LevelSample{}
	}
	buf := make([]byte, toRead)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return LevelSample{}
	}
	n &= ^1
	if n < 2 {
		return LevelSample{}
	}
	*offset = start + int64(n)
	return LevelSample{
		Level:   PCM16Level(buf[:n]),
		Sampled: true,
	}
}
