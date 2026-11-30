package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

// buildAU makes a Sun AU file with the given encoding and sample bytes.
func buildAU(encoding, rate, channels uint32, size uint32, data []byte) []byte {
	var b bytes.Buffer
	be := func(v uint32) { _ = binary.Write(&b, binary.BigEndian, v) }
	b.WriteString(".snd")
	be(32) // data offset: 24-byte header + 8 bytes of annotation
	be(size)
	be(encoding)
	be(rate)
	be(channels)
	b.WriteString("PortaSIP") // annotation, skipped via the offset
	b.Write(data)
	return b.Bytes()
}

func TestAUULawBecomesG711WAV(t *testing.T) {
	samples := bytes.Repeat([]byte{0xFF, 0x7F}, 4000) // 1 s at 8 kHz
	wav, err := AUToWAV(buildAU(auULaw, 8000, 1, uint32(len(samples)), samples))
	if err != nil {
		t.Fatalf("AUToWAV: %v", err)
	}
	info, err := Parse(wav)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if info.FormatName() != "ulaw" || info.SampleRate != 8000 || info.Duration != time.Second {
		t.Errorf("info = %+v, want 1 s of 8 kHz ulaw", info)
	}
	// The usual sender path must accept it.
	if _, _, err := ToPCM16(wav); err != nil {
		t.Errorf("ToPCM16 on converted AU: %v", err)
	}
}

func TestAUUnknownSizeAndALaw(t *testing.T) {
	samples := make([]byte, 800)
	wav, err := AUToWAV(buildAU(auALaw, 8000, 1, auUnknown, samples))
	if err != nil {
		t.Fatalf("AUToWAV: %v", err)
	}
	info, err := Parse(wav)
	if err != nil || info.FormatName() != "alaw" || info.DataLen != 800 {
		t.Errorf("info = %+v err = %v, want 800 bytes of alaw", info, err)
	}
}

func TestAULinear16SwapsByteOrder(t *testing.T) {
	wav, err := AUToWAV(buildAU(auLinear16, 8000, 1, 4, []byte{0x12, 0x34, 0xAB, 0xCD}))
	if err != nil {
		t.Fatalf("AUToWAV: %v", err)
	}
	info, err := Parse(wav)
	if err != nil || info.FormatName() != "pcm" {
		t.Fatalf("info = %+v err = %v", info, err)
	}
	got := wav[info.DataOffset : info.DataOffset+info.DataLen]
	if !bytes.Equal(got, []byte{0x34, 0x12, 0xCD, 0xAB}) {
		t.Errorf("samples = % x, want little-endian", got)
	}
}

func TestAURejectsBadInput(t *testing.T) {
	cases := map[string][]byte{
		"not au":      []byte("RIFF....WAVE"),
		"truncated":   []byte(".snd\x00\x00"),
		"bad offset":  append([]byte(".snd\x00\x00\xff\xff"), make([]byte, 20)...),
		"g721 adpcm":  buildAU(23, 8000, 1, 4, []byte{1, 2, 3, 4}),
		"no channels": buildAU(auULaw, 8000, 0, 4, []byte{1, 2, 3, 4}),
	}
	for name, b := range cases {
		if _, err := AUToWAV(b); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
