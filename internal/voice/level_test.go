package voice

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func makePCM16(amplitude int16, samples int) []byte {
	buf := make([]byte, samples*2)
	for i := range samples {
		v := amplitude
		if i%2 == 1 {
			v = -amplitude
		}
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(v))
	}
	return buf
}

func makeWAVHeader(extraChunks ...struct {
	id   string
	body []byte
}) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(0xffffffff))
	b.WriteString("WAVE")

	// Standard 16-byte PCM fmt chunk.
	b.WriteString("fmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))     // PCM
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))     // mono
	_ = binary.Write(&b, binary.LittleEndian, uint32(16000)) // sample rate
	_ = binary.Write(&b, binary.LittleEndian, uint32(32000)) // byte rate
	_ = binary.Write(&b, binary.LittleEndian, uint16(2))     // block align
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))    // bits/sample

	for _, c := range extraChunks {
		b.WriteString(c.id)
		_ = binary.Write(&b, binary.LittleEndian, uint32(len(c.body)))
		b.Write(c.body)
		if len(c.body)%2 == 1 {
			b.WriteByte(0)
		}
	}

	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(0xffffffff))
	return b.Bytes()
}

func TestPCM16Level(t *testing.T) {
	if got := PCM16Level(nil); got != 0 {
		t.Fatalf("nil pcm = %v, want 0", got)
	}
	if got := PCM16Level([]byte{0x7f}); got != 0 {
		t.Fatalf("single stray byte = %v, want 0", got)
	}
	if got := PCM16Level(makePCM16(0, 64)); got != 0 {
		t.Fatalf("silence = %v, want 0", got)
	}
	if got := PCM16Level(makePCM16(50, 64)); got != 0 {
		t.Fatalf("noise floor below -50dBFS = %v, want 0", got)
	}

	speech := PCM16Level(makePCM16(2400, 128))
	if speech < 0.5 || speech > 0.85 {
		t.Fatalf("normal speech level = %v, want in [0.5, 0.85]", speech)
	}

	loud := PCM16Level(makePCM16(20000, 128))
	if loud != 1 {
		t.Fatalf("loud signal = %v, want 1", loud)
	}
}

func TestReadWAVTailLevelParsesFFmpegLISTHeaderAndTracksGrowth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rec.wav")
	var dataStart, offset int64

	if s := readWAVTailLevel(path, &dataStart, &offset); s.Sampled {
		t.Fatalf("missing file should not sample: %+v", s)
	}

	// ffmpeg-style 78-byte header with LIST/INFO + an odd-length JUNK chunk.
	hdr := makeWAVHeader(
		struct {
			id   string
			body []byte
		}{id: "LIST", body: []byte("INFOISFT\x0e\x00\x00\x00Lavf61.7.100\x00\x00")},
		struct {
			id   string
			body []byte
		}{id: "JUNK", body: []byte("odd")},
	)
	if len(hdr) <= 44 {
		t.Fatalf("expected header > 44 bytes, got %d", len(hdr))
	}

	// Partial header before data chunk: must return Sampled=false.
	if err := os.WriteFile(path, hdr[:len(hdr)-10], 0o600); err != nil {
		t.Fatalf("WriteFile partial: %v", err)
	}
	if s := readWAVTailLevel(path, &dataStart, &offset); s.Sampled || dataStart != 0 {
		t.Fatalf("partial header should not sample: s=%+v dataStart=%d", s, dataStart)
	}

	// Complete header only: discovers dataStart, no PCM samples yet.
	if err := os.WriteFile(path, hdr, 0o600); err != nil {
		t.Fatalf("WriteFile header: %v", err)
	}
	if s := readWAVTailLevel(path, &dataStart, &offset); s.Sampled {
		t.Fatalf("header-only file should not sample: %+v", s)
	}
	if dataStart != int64(len(hdr)) {
		t.Fatalf("dataStart = %d, want %d", dataStart, len(hdr))
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	defer f.Close()

	// Append pure silence right after LIST/INFO metadata — must read 0, never metadata noise!
	if _, err := f.Write(makePCM16(0, 256)); err != nil {
		t.Fatalf("Write silence: %v", err)
	}
	s1 := readWAVTailLevel(path, &dataStart, &offset)
	if !s1.Sampled || s1.Level != 0 {
		t.Fatalf("ffmpeg LIST header + silence = %+v, want Sampled=true Level=0", s1)
	}

	// Second read without new bytes yields Sampled=false.
	if sNone := readWAVTailLevel(path, &dataStart, &offset); sNone.Sampled {
		t.Fatalf("no-growth read should return Sampled=false, got %+v", sNone)
	}

	// Append speech PCM chunk + 1 odd trailing byte to verify 2-byte alignment relative to dataStart.
	speechChunk := append(makePCM16(3000, 128), 0x42)
	if _, err := f.Write(speechChunk); err != nil {
		t.Fatalf("Write speech: %v", err)
	}
	s2 := readWAVTailLevel(path, &dataStart, &offset)
	if !s2.Sampled || s2.Level < 0.55 {
		t.Fatalf("speech sample = %+v, want Sampled=true Level>=0.55", s2)
	}
	if (offset-dataStart)%2 != 0 {
		t.Fatalf("offset %d lost 2-byte alignment relative to dataStart %d", offset, dataStart)
	}

	// Growth exceeding maxLevelChunkBytes (>32KB) keeps alignment relative to dataStart.
	if _, err := f.Write([]byte{0x00}); err != nil { // complete the odd byte
		t.Fatalf("Write pad: %v", err)
	}
	if _, err := f.Write(makePCM16(0, maxLevelChunkBytes)); err != nil {
		t.Fatalf("Write large silent backlog: %v", err)
	}
	sLarge := readWAVTailLevel(path, &dataStart, &offset)
	if !sLarge.Sampled || sLarge.Level != 0 || (offset-dataStart)%2 != 0 {
		t.Fatalf("large window read = %+v offset=%d dataStart=%d", sLarge, offset, dataStart)
	}

	// Closed session refuses to read disk.
	sess := &osRecordingSession{closed: true, outPath: path}
	if sClosed := sess.ReadLevel(); sClosed.Sampled {
		t.Fatalf("closed session should not sample: %+v", sClosed)
	}
}

func TestOSRecordingSessionConcurrentReadLevelAndCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "race.wav")
	data := append(makeWAVHeader(), makePCM16(2400, 256)...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	exited := make(chan struct{})
	close(exited)
	sess := &osRecordingSession{
		outPath: path,
		cancel:  func() {},
		exited:  exited,
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_ = sess.ReadLevel()
			}
		}()
	}
	_ = sess.Cancel()
	wg.Wait()
}
