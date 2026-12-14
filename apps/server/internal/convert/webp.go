package convert

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
)

// WebPInfo reads the animation flag and canvas size from an extended-format (VP8X) WebP header, which is what
// ffmpeg writes for pictures with alpha and for animations. Other files report not animated and no size.
func WebPInfo(data []byte) (animated bool, width, height uint32) {
	if len(data) < 30 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" || string(data[12:16]) != "VP8X" {
		return false, 0, 0
	}
	animated = data[20]&0x02 != 0
	width = uint32(data[24]) | uint32(data[25])<<8 | uint32(data[26])<<16
	height = uint32(data[27]) | uint32(data[28])<<8 | uint32(data[29])<<16
	return animated, width + 1, height + 1
}

// WebPFrames counts the frames (ANMF chunks) of an animated WebP; a still WebP or any other file has 0.
func WebPFrames(data []byte) int {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0
	}
	n := 0
	for _, c := range riffChunks(data) {
		if c.id == "ANMF" {
			n++
		}
	}
	return n
}

// FirstWebPFrame turns the first frame of an animated WebP into a still WebP, which ffmpeg 5.1 can read (it has
// no animated WebP decoder).
func FirstWebPFrame(data []byte) ([]byte, error) {
	for _, c := range riffChunks(data) {
		if c.id != "ANMF" {
			continue
		}
		if len(c.data) < 16 {
			break
		}
		var alpha, image *riffChunk
		for _, f := range riffChunksFrom(c.data, 16) {
			switch f.id {
			case "ALPH":
				alpha = &f
			case "VP8 ", "VP8L":
				image = &f
			}
		}
		if image == nil {
			break
		}
		if image.id == "VP8L" || alpha == nil { // VP8L carries its own alpha
			return assembleWebP([]riffChunk{*image}), nil
		}
		head := make([]byte, 10)
		head[0] = 0x10                 // alpha
		copy(head[4:10], c.data[6:12]) // the frame's width-1 and height-1, 24 bits each
		return assembleWebP([]riffChunk{{id: "VP8X", data: head}, *alpha, *image}), nil
	}
	return nil, Errorf("the sticker's first frame can't be read")
}

// Describe says what a file is, for the logs: what WhatsApp called it, its suffix and size, and what its first
// bytes show it really is.
func Describe(in Input) string {
	var b strings.Builder
	if in.Origin != "" {
		b.WriteString(in.Origin)
		b.WriteString(" → ")
	}
	suffix := in.Suffix
	if suffix == "" {
		suffix = "no suffix"
	}
	fmt.Fprintf(&b, "%s %.1f KB, %s", suffix, float64(len(in.Data))/1024, content(in.Data))
	return b.String()
}

func content(data []byte) string {
	has := func(prefix string) bool { return bytes.HasPrefix(data, []byte(prefix)) }
	riff := func(form string) bool { return len(data) >= 12 && has("RIFF") && string(data[8:12]) == form }
	switch {
	case len(data) == 0:
		return "empty"
	case riff("WEBP"):
		animated, w, h := WebPInfo(data)
		frames := WebPFrames(data)
		switch {
		case animated || frames > 0:
			plural := "s"
			if frames == 1 {
				plural = ""
			}
			return fmt.Sprintf("animated WebP %dx%d, %d frame%s", w, h, frames, plural)
		case w > 0:
			return fmt.Sprintf("still WebP %dx%d", w, h)
		}
		return "still WebP"
	case has("\xff\xd8\xff"):
		return "JPEG"
	case has("\x89PNG"):
		return "PNG"
	case has("GIF8"):
		return "GIF"
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		return "MP4/MOV"
	case has("\x1a\x45\xdf\xa3"):
		return "Matroska/WebM"
	case has("OggS"):
		if s := OggSeconds(data); s > 0 {
			return fmt.Sprintf("Ogg, %.1f s", s)
		}
		return "Ogg"
	case has("ID3"), has("\xff\xfb"), has("\xff\xf3"):
		return "MP3"
	case riff("WAVE"):
		return "WAV"
	case has("#!AMR"):
		return "AMR"
	case has("PK\x03\x04"):
		return "ZIP (a Lottie sticker?)"
	}
	return fmt.Sprintf("unknown content % x", data[:min(8, len(data))])
}

// WhatsAppExif is WhatsApp's sticker metadata: a big-endian TIFF block whose one tag, 0x5741 ("WA"), holds JSON.
func WhatsAppExif(payload []byte) []byte {
	out := []byte{'M', 'M', 0, 0x2a}
	out = binary.BigEndian.AppendUint32(out, 8)                    // first IFD
	out = binary.BigEndian.AppendUint16(out, 1)                    // one entry
	out = binary.BigEndian.AppendUint16(out, 0x5741)               // tag
	out = binary.BigEndian.AppendUint16(out, 7)                    // UNDEFINED
	out = binary.BigEndian.AppendUint32(out, uint32(len(payload))) //nolint:gosec // sticker metadata is a few hundred bytes
	out = binary.BigEndian.AppendUint32(out, 26)                   // value offset
	out = binary.BigEndian.AppendUint32(out, 0)                    // no next IFD
	return append(out, payload...)
}

type riffChunk struct {
	id   string
	data []byte
}

func riffChunks(data []byte) []riffChunk { return riffChunksFrom(data, 12) }

// riffChunksFrom reads the chunks that start at pos: 12 in a whole file, 16 inside an ANMF frame.
func riffChunksFrom(data []byte, pos int) []riffChunk {
	var chunks []riffChunk
	for pos+8 <= len(data) {
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		end := min(pos+8+size, len(data))
		chunks = append(chunks, riffChunk{id: string(data[pos : pos+4]), data: data[pos+8 : end]})
		pos += 8 + size + size&1
	}
	return chunks
}

// AddWebPExif puts an EXIF chunk (replacing any old one) into an extended WebP and sets its EXIF flag.
func AddWebPExif(data, exif []byte) ([]byte, error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, Errorf("the sticker isn't a WebP file")
	}
	chunks := riffChunks(data)
	if len(chunks) == 0 || chunks[0].id != "VP8X" || len(chunks[0].data) == 0 {
		return nil, Errorf("the sticker isn't an extended WebP")
	}
	head := bytes.Clone(chunks[0].data)
	head[0] |= 0x08
	kept := []riffChunk{{id: "VP8X", data: head}}
	for _, c := range chunks[1:] {
		if c.id != "EXIF" {
			kept = append(kept, c)
		}
	}
	kept = append(kept, riffChunk{id: "EXIF", data: exif})
	return assembleWebP(kept), nil
}

// assembleWebP writes chunks as a WebP file.
func assembleWebP(chunks []riffChunk) []byte {
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c.id...)
		body = binary.LittleEndian.AppendUint32(body, uint32(len(c.data))) //nolint:gosec // stickers are at most 500 KB
		body = append(body, c.data...)
		if len(c.data)%2 == 1 {
			body = append(body, 0)
		}
	}
	out := []byte("RIFF")
	out = binary.LittleEndian.AppendUint32(out, uint32(len(body))) //nolint:gosec // stickers are at most 500 KB
	return append(out, body...)
}

// OggSeconds is the length of an Ogg Opus file: the last page's granule position minus the pre-skip, at 48 kHz.
// It returns 0 for anything it can't read.
func OggSeconds(data []byte) float64 {
	const pageHeader = 27
	var preSkip, last uint64
	for pos := 0; pos+pageHeader <= len(data); {
		if string(data[pos:pos+4]) != "OggS" {
			return 0
		}
		granule := binary.LittleEndian.Uint64(data[pos+6 : pos+14])
		segments := int(data[pos+26])
		if pos+pageHeader+segments > len(data) {
			break
		}
		size := 0
		for _, s := range data[pos+pageHeader : pos+pageHeader+segments] {
			size += int(s)
		}
		payload := data[pos+pageHeader+segments : min(pos+pageHeader+segments+size, len(data))]
		if bytes.HasPrefix(payload, []byte("OpusHead")) && len(payload) >= 12 {
			preSkip = uint64(binary.LittleEndian.Uint16(payload[10:12]))
		}
		if granule != math.MaxUint64 {
			last = granule
		}
		pos += pageHeader + segments + size
	}
	if last <= preSkip {
		return 0
	}
	return float64(last-preSkip) / 48000
}
