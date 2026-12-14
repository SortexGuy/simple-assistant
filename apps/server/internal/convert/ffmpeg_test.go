package convert

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fixture makes a small media file with ffmpeg's test sources; the test is skipped without ffmpeg.
func fixture(t *testing.T, name string, args ...string) Input {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	path := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("ffmpeg", append(append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...), path)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture %s: %v\n%s", name, err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return Input{Data: data, Suffix: filepath.Ext(name)}
}

func picture(t *testing.T) Input {
	return fixture(t, "pic.png", "-f", "lavfi", "-i", "testsrc=size=640x480", "-frames:v", "1")
}

func videoWithSound(t *testing.T) Input {
	return fixture(t, "clip.mp4", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", "4", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-shortest")
}

func silentVideo(t *testing.T) Input {
	return fixture(t, "silent.mp4", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-t", "3", "-pix_fmt", "yuv420p", "-c:v", "libx264")
}

func voiceNote(t *testing.T) Input {
	return fixture(t, "voice.ogg", "-f", "lavfi", "-i", "sine=frequency=300:duration=5", "-c:a", "libopus")
}

// animatedSticker is a 2-second animated WebP sticker, which the converter's ffmpeg 5.1 can't decode.
func animatedSticker(t *testing.T) Input {
	return fixture(t, "anim.webp", "-f", "lavfi", "-i", "testsrc=size=512x512:rate=5", "-frames:v", "10",
		"-c:v", "libwebp_anim", "-loop", "0")
}

// oneFrameSticker looks still but is stored as an animation with one frame, as some sticker makers save them.
// libwebp_anim writes a lone frame as a still file, so the animation is put together here.
func oneFrameSticker(t *testing.T) Input {
	t.Helper()
	still := fixture(t, "still.webp", "-f", "lavfi", "-i", "testsrc=size=512x512", "-frames:v", "1",
		"-vf", "format=rgba,colorchannelmixer=aa=0.5,format=yuva420p", "-c:v", "libwebp")
	frame := []byte{0, 0, 0, 0, 0, 0, 0xff, 1, 0, 0xff, 1, 0, 0xe8, 3, 0, 0} // at 0,0, 512x512, 1000 ms
	var ids []string
	for _, c := range riffChunks(still.Data) {
		ids = append(ids, c.id)
		if c.id == "ALPH" || c.id == "VP8 " || c.id == "VP8L" {
			frame = append(frame, chunk(c.id, c.data)...)
		}
	}
	if !slices.Contains(ids, "ALPH") {
		t.Fatalf("the fixture should have an alpha chunk, has %q", ids)
	}
	return Input{Data: vp8x(0x12, 512, 512, chunk("ANIM", make([]byte, 6)), chunk("ANMF", frame)), Suffix: ".webp"}
}

// quick fails a test with a short timeout instead of the 2 minutes a hung ffmpeg would take.
func quick(t *testing.T) FFmpeg { return FFmpeg{Dir: t.TempDir(), Timeout: 20 * time.Second} }

func TestPictureBecomesAStillSticker(t *testing.T) {
	out, err := FFmpeg{Dir: t.TempDir()}.Sticker(context.Background(), picture(t))
	if err != nil {
		t.Fatal(err)
	}
	animated, w, h := WebPInfo(out)
	if len(out) > StaticLimit || animated || w != 512 || h != 512 {
		t.Fatalf("%d bytes, animated %v, %dx%d", len(out), animated, w, h)
	}
}

func TestVideoBecomesAnAnimatedSticker(t *testing.T) {
	out, err := FFmpeg{Dir: t.TempDir()}.Sticker(context.Background(), silentVideo(t))
	if err != nil {
		t.Fatal(err)
	}
	if animated, w, h := WebPInfo(out); len(out) > AnimatedLimit || !animated || w != 512 || h != 512 {
		t.Fatalf("%d bytes, animated %v, %dx%d", len(out), animated, w, h)
	}
}

func TestAudioIsCutIntoOggOpus(t *testing.T) {
	out, err := FFmpeg{Dir: t.TempDir()}.Audio(context.Background(), videoWithSound(t), Clip{Start: 1, Duration: 2}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(out), "OggS") {
		t.Fatal("not an Ogg file")
	}
	if s := OggSeconds(out); s < 1.8 || s > 2.2 {
		t.Fatalf("clip of %v seconds", s)
	}
	if _, err := (FFmpeg{Dir: t.TempDir()}).Audio(context.Background(), silentVideo(t), Clip{Duration: 2}, false); !isUserError(err) {
		t.Fatalf("a silent video has no audio: %v", err)
	}
}

func TestStreamsTellPicturesFromSound(t *testing.T) {
	f := FFmpeg{Dir: t.TempDir()}
	for _, c := range []struct {
		in   Input
		want []string
	}{{videoWithSound(t), []string{"audio", "video"}}, {silentVideo(t), []string{"video"}}, {voiceNote(t), []string{"audio"}}} {
		got, err := f.Streams(context.Background(), c.in)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Fatalf("%s: %v, want %v", c.in.Suffix, got, c.want)
		}
	}
}

func TestSoundStickerFromAVideoWithSound(t *testing.T) {
	v := videoWithSound(t)
	got, err := FFmpeg{Dir: t.TempDir()}.SoundSticker(context.Background(), v, v, Clip{Start: 0, Duration: 3}, true)
	if err != nil {
		t.Fatal(err)
	}
	checkSoundSticker(t, got)
}

func TestSoundStickerFromAPictureAndAVoiceNote(t *testing.T) {
	got, err := FFmpeg{Dir: t.TempDir()}.SoundSticker(context.Background(), picture(t), voiceNote(t), Clip{Duration: 3}, false)
	if err != nil {
		t.Fatal(err)
	}
	checkSoundSticker(t, got)
}

func checkSoundSticker(t *testing.T, got SoundSticker) {
	t.Helper()
	if animated, _, _ := WebPInfo(got.WebP); !animated || len(got.WebP) > AnimatedLimit {
		t.Fatalf("webp: animated %v, %d bytes", animated, len(got.WebP))
	}
	var exif []byte
	for _, c := range riffChunks(got.WebP) {
		if c.id == "EXIF" {
			exif = c.data
		}
	}
	if !strings.Contains(string(exif), `"sound-sha256":"`) || !strings.Contains(string(exif), "Sonidos") {
		t.Fatalf("exif %q", exif)
	}
	if s := OggSeconds(got.Ogg); s < 2.8 || s > 3.2 {
		t.Fatalf("sound of %v seconds", s)
	}
}

func TestBadInputsAreUserErrors(t *testing.T) {
	f := FFmpeg{Dir: t.TempDir()}
	ctx := context.Background()
	if _, err := f.Sticker(ctx, Input{Data: []byte("x"), Suffix: ".exe"}); !isUserError(err) {
		t.Fatalf("unknown type: %v", err)
	}
	if _, err := f.Sticker(ctx, Input{Suffix: ".jpg"}); !isUserError(err) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := f.Sticker(ctx, Input{Data: []byte("x"), Suffix: ".ogg"}); !isUserError(err) {
		t.Fatalf("audio as a sticker: %v", err)
	}
	if _, err := f.Audio(ctx, Input{Data: []byte("x"), Suffix: ".png"}, Clip{Duration: 1}, false); !isUserError(err) {
		t.Fatalf("picture as audio: %v", err)
	}
}

func isUserError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

func TestSoundStickerFromAnAnimatedSticker(t *testing.T) {
	got, err := quick(t).SoundSticker(context.Background(), animatedSticker(t), voiceNote(t), Clip{Duration: 3}, false)
	if err != nil {
		t.Fatal(err)
	}
	checkSoundSticker(t, got)
	if n := WebPFrames(got.WebP); n < 2 {
		t.Fatalf("%d frames", n)
	}
}

func TestSoundStickerFromAOneFrameSticker(t *testing.T) {
	got, err := quick(t).SoundSticker(context.Background(), oneFrameSticker(t), voiceNote(t), Clip{Duration: 3}, false)
	if err != nil {
		t.Fatal(err)
	}
	checkSoundSticker(t, got)
	if n := WebPFrames(got.WebP); n != 2 {
		t.Fatalf("%d frames, want 2", n)
	}
}

func TestStickerFromAnAnimatedSticker(t *testing.T) {
	out, err := quick(t).Sticker(context.Background(), animatedSticker(t))
	if err != nil {
		t.Fatal(err)
	}
	if animated, w, h := WebPInfo(out); !animated || w != 512 || h != 512 || len(out) > AnimatedLimit || WebPFrames(out) < 2 {
		t.Fatalf("%d bytes, animated %v, %dx%d, %d frames", len(out), animated, w, h, WebPFrames(out))
	}
}

func TestStickerFromAOneFrameSticker(t *testing.T) {
	out, err := quick(t).Sticker(context.Background(), oneFrameSticker(t))
	if err != nil {
		t.Fatal(err)
	}
	if animated, w, h := WebPInfo(out); animated || w != 512 || h != 512 || len(out) > StaticLimit {
		t.Fatalf("%d bytes, animated %v, %dx%d", len(out), animated, w, h)
	}
}

func TestUnreadablePictureFailsFast(t *testing.T) {
	start := time.Now()
	_, err := quick(t).SoundSticker(context.Background(), Input{Data: []byte("not really a png"), Suffix: ".png"}, voiceNote(t),
		Clip{Duration: 3}, false)
	if !isUserError(err) || strings.Contains(err.Error(), "too long") || time.Since(start) > 10*time.Second {
		t.Fatalf("after %v: %v", time.Since(start), err)
	}
}
