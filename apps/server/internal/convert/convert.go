// Package convert turns WhatsApp media into stickers, sound stickers and voice notes with ffmpeg.
//
// ffmpeg is not in Fidus's distroless image, so the conversions run in a separate `converter` container
// (`assistant convert`, see Handler) and Fidus calls it through Client. Both sides share the Converter interface.
package convert

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// WhatsApp's sticker limits: 512x512 WebP, at most 100 KB still or 500 KB animated.
const (
	StaticLimit    = 100 << 10
	AnimatedLimit  = 500 << 10
	MaxSourceBytes = 32 << 20
)

// Error is a conversion the owner asked for that can't be done; its text is shown to them.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func Errorf(format string, args ...any) error { return &Error{msg: fmt.Sprintf(format, args...)} }

// Input is a file to convert; Suffix (".jpg", ".mp4", ".ogg", ".webp", …) says what it is.
type Input struct {
	Data   []byte
	Suffix string
	// Origin is what WhatsApp said about the file ("sticker image/webp 512x512, not animated"), for the logs only;
	// it never reaches the converter.
	Origin string
}

// Clip is the part of a file to use, in seconds.
type Clip struct {
	Start    float64
	Duration float64
}

type SoundSticker struct {
	WebP []byte
	Ogg  []byte
}

type Converter interface {
	// Sticker turns a picture, GIF or video into a 512x512 WebP within WhatsApp's limits.
	Sticker(ctx context.Context, src Input) ([]byte, error)
	// Audio cuts the sound of an audio or video file into Ogg Opus; music keeps more than speech.
	Audio(ctx context.Context, src Input, clip Clip, music bool) ([]byte, error)
	// Streams lists the stream types in a file, e.g. ["video", "audio"]; a still picture is ["video"].
	Streams(ctx context.Context, src Input) ([]string, error)
	// SoundSticker builds an animated WebP whose sticker EXIF names the Ogg sound. The picture uses the same part
	// of the video when both come from one file (sameSource), otherwise its beginning.
	SoundSticker(ctx context.Context, visual, sound Input, clip Clip, sameSource bool) (SoundSticker, error)
}

var (
	stillSuffixes    = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}
	animatedSuffixes = map[string]bool{".mp4": true, ".gif": true, ".mov": true, ".webm": true, ".mkv": true, ".3gp": true}
	audioSuffixes    = map[string]bool{".ogg": true, ".opus": true, ".mp3": true, ".m4a": true, ".aac": true, ".wav": true, ".amr": true}
)

// IsStill tells whether a suffix is a still picture.
func IsStill(suffix string) bool { return stillSuffixes[strings.ToLower(suffix)] }

const fit512 = "scale=512:512:force_original_aspect_ratio=decrease,format=rgba," +
	"pad=512:512:(ow-iw)/2:(oh-ih)/2:color=black@0,setsar=1"

// secondFrameMark changes the corner pixel's alpha by 1/255 on the second frame: libwebp merges identical
// frames, and a sound sticker must be animated.
const secondFrameMark = "geq=r='r(X,Y)':g='g(X,Y)':b='b(X,Y)':" +
	"a='if(eq(N,1)*eq(X,0)*eq(Y,0),if(gte(alpha(X,Y),128),alpha(X,Y)-1,alpha(X,Y)+1),alpha(X,Y))'"

var (
	stillQualities = []string{"80", "60", "40", "20"}
	// (frames per second, seconds, quality), tried in order until the file fits.
	animatedAttempts = [][3]string{{"15", "6", "60"}, {"12", "5", "45"}, {"10", "4", "30"}, {"8", "3", "20"}}
	// (frames per second, quality): the clip keeps its length so picture and sound stay together.
	soundStickerAttempts = [][2]string{{"15", "60"}, {"12", "45"}, {"10", "35"}, {"8", "25"}, {"6", "15"}}
)

// StickerPack is the metadata WhatsApp shows for a sound sticker.
var StickerPack = map[string]any{"sticker-pack-id": "fidus-sounds", "sticker-pack-name": "Sonidos", "emojis": []string{"🔊"}}

// FFmpeg runs the conversions with the ffmpeg and ffprobe binaries on PATH.
type FFmpeg struct {
	// Dir holds the temporary files; empty means the system's temp directory.
	Dir     string
	Timeout time.Duration
}

func num(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

func (f FFmpeg) timeout() time.Duration {
	if f.Timeout > 0 {
		return f.Timeout
	}
	return 2 * time.Minute
}

// work makes a private directory for one conversion and writes the inputs into it.
func (f FFmpeg) work(inputs ...Input) (string, []string, error) {
	dir, err := os.MkdirTemp(f.Dir, "convert-")
	if err != nil {
		return "", nil, err
	}
	paths := make([]string, len(inputs))
	for i, in := range inputs {
		if len(in.Data) == 0 {
			os.RemoveAll(dir)
			return "", nil, Errorf("the file is empty")
		}
		if len(in.Data) > MaxSourceBytes {
			os.RemoveAll(dir)
			return "", nil, Errorf("that file is too big")
		}
		suffix := strings.ToLower(in.Suffix)
		if !stillSuffixes[suffix] && !animatedSuffixes[suffix] && !audioSuffixes[suffix] {
			os.RemoveAll(dir)
			return "", nil, Errorf("unsupported file type %q", in.Suffix)
		}
		paths[i] = filepath.Join(dir, fmt.Sprintf("in%d%s", i, suffix))
		if err := os.WriteFile(paths[i], in.Data, 0o600); err != nil {
			os.RemoveAll(dir)
			return "", nil, err
		}
	}
	return dir, paths, nil
}

func (f FFmpeg) run(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, args...)...) //nolint:gosec // fixed binary, arguments built here
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			slog.Warn("convert: ffmpeg took too long", "timeout", f.timeout(), "args", strings.Join(args, " "),
				"stderr", strings.Join(lines[max(0, len(lines)-5):], " | "))
			return Errorf("the conversion took too long")
		}
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			return Errorf("ffmpeg failed: %s", last)
		}
		return Errorf("ffmpeg failed")
	}
	return nil
}

// readableWebP gets an animated WebP sticker past ffmpeg 5.1, which can't decode animated WebP and, given one
// as a looping picture, retries until the timeout. A real 512x512 animation that fits is kept as it is
// (keep); a one-frame animation, as some sticker makers save still stickers, becomes the still picture it shows.
func readableWebP(src Input) (out Input, keep bool, err error) {
	frames := WebPFrames(src.Data)
	if frames == 0 {
		return src, false, nil
	}
	if _, w, h := WebPInfo(src.Data); frames > 1 && w == 512 && h == 512 && len(src.Data) <= AnimatedLimit {
		return src, true, nil
	}
	still, err := FirstWebPFrame(src.Data)
	if err != nil {
		return Input{}, false, err
	}
	return Input{Data: still, Suffix: ".webp", Origin: src.Origin}, false, nil
}

func (f FFmpeg) Sticker(ctx context.Context, src Input) ([]byte, error) {
	src, keep, err := readableWebP(src)
	if err != nil {
		return nil, err
	}
	if keep {
		return src.Data, nil
	}
	dir, in, err := f.work(src)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "out.webp")
	suffix := strings.ToLower(src.Suffix)
	switch {
	case stillSuffixes[suffix]:
		for _, q := range stillQualities {
			if err := f.run(ctx, "-i", in[0], "-vf", fit512, "-frames:v", "1", "-c:v", "libwebp", "-quality", q, out); err != nil {
				return nil, err
			}
			if data, err := os.ReadFile(out); err == nil && len(data) <= StaticLimit { //nolint:gosec // our own temp file
				return data, nil
			}
		}
		return nil, Errorf("the picture doesn't fit in a 100 KB sticker")
	case animatedSuffixes[suffix]:
		for _, a := range animatedAttempts {
			fps, secs, q := a[0], a[1], a[2]
			if err := f.run(ctx, "-t", secs, "-i", in[0], "-an", "-vf", "fps="+fps+","+fit512,
				"-c:v", "libwebp_anim", "-quality", q, "-loop", "0", out); err != nil {
				return nil, err
			}
			if data, err := os.ReadFile(out); err == nil && len(data) <= AnimatedLimit { //nolint:gosec // our own temp file
				return data, nil
			}
		}
		return nil, Errorf("the video doesn't fit in a 500 KB sticker")
	}
	return nil, Errorf("reply to a photo, GIF or video to make a sticker")
}

func (f FFmpeg) audio(ctx context.Context, in, out string, clip Clip, music bool) ([]byte, error) {
	app := "voip"
	if music {
		app = "audio"
	}
	if err := f.run(ctx, "-ss", num(clip.Start), "-t", num(clip.Duration), "-i", in,
		"-vn", "-ac", "1", "-ar", "48000", "-c:a", "libopus", "-b:a", "48k", "-application", app, out); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(out) //nolint:gosec // our own temp file
	if err != nil || len(data) == 0 || OggSeconds(data) == 0 {
		return nil, Errorf("that message has no audio to cut")
	}
	return data, nil
}

func (f FFmpeg) Audio(ctx context.Context, src Input, clip Clip, music bool) ([]byte, error) {
	if stillSuffixes[strings.ToLower(src.Suffix)] {
		return nil, Errorf("a picture has no sound")
	}
	dir, in, err := f.work(src)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	return f.audio(ctx, in[0], filepath.Join(dir, "out.ogg"), clip, music)
}

func (f FFmpeg) Streams(ctx context.Context, src Input) ([]string, error) {
	dir, in, err := f.work(src)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0", in[0]).Output() //nolint:gosec // fixed binary, our own temp file
	if err != nil {
		return nil, Errorf("couldn't read that file")
	}
	var streams []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(strings.TrimSuffix(line, ",")); line != "" && !seen[line] {
			seen[line] = true
			streams = append(streams, line)
		}
	}
	return streams, nil
}

func (f FFmpeg) SoundSticker(ctx context.Context, visual, sound Input, clip Clip, sameSource bool) (SoundSticker, error) {
	visual, keep, err := readableWebP(visual)
	if err != nil {
		return SoundSticker{}, err
	}
	dir, in, err := f.work(visual, sound)
	if err != nil {
		return SoundSticker{}, err
	}
	defer os.RemoveAll(dir)
	ogg, err := f.audio(ctx, in[1], filepath.Join(dir, "out.ogg"), clip, true)
	if err != nil {
		return SoundSticker{}, err
	}
	sum := sha256.Sum256(ogg)
	meta := map[string]any{"sound-sha256": base64.StdEncoding.EncodeToString(sum[:])}
	for k, v := range StickerPack {
		meta[k] = v
	}
	payload, err := json.Marshal(meta)
	if err != nil {
		return SoundSticker{}, err
	}
	exif := WhatsAppExif(payload)
	if keep {
		data, err := AddWebPExif(visual.Data, exif)
		if err != nil {
			return SoundSticker{}, err
		}
		if len(data) > AnimatedLimit {
			return SoundSticker{}, Errorf("the sticker doesn't fit in 500 KB with its sound")
		}
		return SoundSticker{WebP: data, Ogg: ogg}, nil
	}

	var attempts [][]string
	if stillSuffixes[strings.ToLower(visual.Suffix)] {
		for _, q := range stillQualities {
			// The loop filter repeats the one decoded frame; the -loop 1 input option would instead keep
			// re-reading a picture ffmpeg can't decode until the timeout.
			attempts = append(attempts, []string{"-framerate", "1", "-i", in[0], "-frames:v", "2",
				"-vf", "loop=loop=1:size=1," + fit512 + "," + secondFrameMark, "-c:v", "libwebp_anim", "-quality", q})
		}
	} else {
		seek := 0.0
		if sameSource {
			seek = clip.Start
		}
		for _, a := range soundStickerAttempts {
			attempts = append(attempts, []string{"-ss", num(seek), "-t", num(clip.Duration), "-i", in[0], "-an",
				"-vf", "fps=" + a[0] + "," + fit512, "-c:v", "libwebp_anim", "-quality", a[1]})
		}
	}
	out := filepath.Join(dir, "out.webp")
	for _, args := range attempts {
		if err := f.run(ctx, append(args, "-loop", "0", out)...); err != nil {
			return SoundSticker{}, err
		}
		data, err := os.ReadFile(out) //nolint:gosec // our own temp file
		if err != nil {
			return SoundSticker{}, err
		}
		if data, err = AddWebPExif(data, exif); err != nil {
			return SoundSticker{}, err
		}
		if len(data) <= AnimatedLimit {
			return SoundSticker{WebP: data, Ogg: ogg}, nil
		}
	}
	return SoundSticker{}, Errorf("the picture doesn't fit in a 500 KB sticker; try a shorter part")
}
