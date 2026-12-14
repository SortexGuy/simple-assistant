package convert

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// vp8x builds a minimal extended WebP: a VP8X chunk with the given flags and canvas, plus one extra chunk.
func vp8x(flags byte, width, height uint32, extra ...[]byte) []byte {
	head := make([]byte, 10)
	head[0] = flags
	w, h := width-1, height-1
	head[4], head[5], head[6] = byte(w), byte(w>>8), byte(w>>16)
	head[7], head[8], head[9] = byte(h), byte(h>>8), byte(h>>16)
	body := []byte("WEBP")
	body = append(body, chunk("VP8X", head)...)
	for _, e := range extra {
		body = append(body, e...)
	}
	out := []byte("RIFF")
	out = binary.LittleEndian.AppendUint32(out, uint32(len(body)))
	return append(out, body...)
}

func chunk(id string, data []byte) []byte {
	out := append([]byte(id), binary.LittleEndian.AppendUint32(nil, uint32(len(data)))...)
	out = append(out, data...)
	if len(data)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

func TestWebPInfoReadsAnimationAndCanvas(t *testing.T) {
	animated, w, h := WebPInfo(vp8x(0x02, 512, 300))
	if !animated || w != 512 || h != 300 {
		t.Fatalf("animated %v %dx%d", animated, w, h)
	}
	animated, w, h = WebPInfo(vp8x(0x10, 512, 512))
	if animated || w != 512 || h != 512 {
		t.Fatalf("still: animated %v %dx%d", animated, w, h)
	}
	if animated, w, h := WebPInfo([]byte("RIFF....WEBPVP8 nothing here at all")); animated || w != 0 || h != 0 {
		t.Fatal("a simple WebP has no VP8X header to read")
	}
}

func TestWhatsAppExifIsABigEndianTiffWithOneTag(t *testing.T) {
	payload := []byte(`{"a":1}`)
	exif := WhatsAppExif(payload)
	want := []byte{'M', 'M', 0, 0x2a, 0, 0, 0, 8, 0, 1, 0x57, 0x41, 0, 7, 0, 0, 0, byte(len(payload)), 0, 0, 0, 26, 0, 0, 0, 0}
	if !bytes.Equal(exif[:26], want) || !bytes.Equal(exif[26:], payload) {
		t.Fatalf("% x", exif)
	}
}

func TestAddWebPExifReplacesTheOldChunkAndSetsTheFlag(t *testing.T) {
	src := vp8x(0x02, 512, 512, chunk("ANIM", []byte{1, 2, 3, 4, 5, 6}), chunk("EXIF", []byte("old")))
	out, err := AddWebPExif(src, []byte("new!!"))
	if err != nil {
		t.Fatal(err)
	}
	chunks := riffChunks(out)
	if len(chunks) != 3 || chunks[0].id != "VP8X" || chunks[1].id != "ANIM" || chunks[2].id != "EXIF" {
		t.Fatalf("chunks %+v", chunks)
	}
	if chunks[0].data[0] != 0x02|0x08 {
		t.Fatalf("flags %#x", chunks[0].data[0])
	}
	if string(chunks[2].data) != "new!!" {
		t.Fatalf("exif %q", chunks[2].data)
	}
	if size := binary.LittleEndian.Uint32(out[4:8]); int(size) != len(out)-8 {
		t.Fatalf("RIFF size %d for %d bytes", size, len(out))
	}
	if _, err := AddWebPExif([]byte("not a webp at all"), nil); err == nil {
		t.Fatal("a non-WebP must be refused")
	}
	simple := append([]byte("RIFF\x0c\x00\x00\x00WEBP"), chunk("VP8 ", []byte{0, 0})...)
	if _, err := AddWebPExif(simple, nil); err == nil {
		t.Fatal("a simple WebP has no VP8X to flag")
	}
}

// oggPage builds one Ogg page with a single segment.
func oggPage(granule uint64, payload []byte) []byte {
	p := []byte("OggS")
	p = append(p, 0, 0)
	p = binary.LittleEndian.AppendUint64(p, granule)
	p = append(p, make([]byte, 12)...) // serial, sequence, checksum
	p = append(p, 1, byte(len(payload)))
	return append(p, payload...)
}

func TestOggDurationUsesTheLastGranuleMinusPreSkip(t *testing.T) {
	head := append([]byte("OpusHead"), 1, 1)
	head = binary.LittleEndian.AppendUint16(head, 312)
	head = append(head, make([]byte, 7)...)
	data := append(oggPage(0, head), oggPage(48000*3+312, []byte("audio"))...)
	data = append(data, oggPage(48000*7+312, []byte("more"))...)
	if got := OggSeconds(data); got != 7 {
		t.Fatalf("seconds %v", got)
	}
	if got := OggSeconds([]byte("nothing")); got != 0 {
		t.Fatalf("garbage: %v", got)
	}
}

func TestWebPFramesCountsAnimationFrames(t *testing.T) {
	anim := vp8x(0x02, 512, 512, chunk("ANIM", make([]byte, 6)), chunk("ANMF", make([]byte, 20)), chunk("ANMF", make([]byte, 20)))
	if n := WebPFrames(anim); n != 2 {
		t.Fatalf("%d frames", n)
	}
	if n := WebPFrames(vp8x(0x10, 512, 512, chunk("VP8L", []byte{1, 2}))); n != 0 {
		t.Fatalf("a still WebP has %d frames", n)
	}
}

func TestDescribeSaysWhatAFileReallyIs(t *testing.T) {
	oneFrame := vp8x(0x12, 512, 512, chunk("ANIM", make([]byte, 6)), chunk("ANMF", make([]byte, 20)))
	for _, c := range []struct {
		in   Input
		want []string
	}{
		{Input{Data: oneFrame, Suffix: ".webp", Origin: "sticker image/webp"}, []string{"sticker image/webp", ".webp", "animated WebP 512x512, 1 frame"}},
		{Input{Data: vp8x(0x10, 512, 512, chunk("VP8L", []byte{1, 2})), Suffix: ".webp"}, []string{"still WebP 512x512"}},
		{Input{Data: []byte("\xff\xd8\xff\xe0 jpeg"), Suffix: ".jpg"}, []string{".jpg", "JPEG"}},
		{Input{Data: oneFrame, Suffix: ".jpg"}, []string{".jpg", "animated WebP"}},
		{Input{Data: []byte("\x00\x00\x00\x18ftypisom"), Suffix: ".mp4"}, []string{"MP4/MOV"}},
		{Input{Data: []byte("OggS...."), Suffix: ".ogg"}, []string{"Ogg"}},
		{Input{Data: []byte("PK\x03\x04 lottie"), Suffix: ".webp"}, []string{"ZIP"}},
		{Input{Data: []byte("what is this"), Suffix: ".png"}, []string{"unknown content"}},
	} {
		got := Describe(c.in)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("Describe = %q, want it to contain %q", got, w)
			}
		}
	}
}
