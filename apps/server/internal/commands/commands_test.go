package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gabo-div/n8n-assistant/server/internal/convert"
)

func TestParse(t *testing.T) {
	for text, want := range map[string]Command{
		"#s":              {Action: Sticker},
		"  #S  ":          {Action: Sticker},
		"#ss":             {Action: SoundSticker},
		"#ss 2-6":         {Action: SoundSticker, Args: "2-6"},
		"#a 5-12":         {Action: Voice, Args: "5-12"},
		"#k risa fuerte":  {Action: SaveSound, Args: "risa fuerte"},
		"#k risa\n0:05-9": {Action: SaveSound, Args: "risa\n0:05-9"},
		"#p risa":         {Action: PlaySound, Args: "risa"},
		"#p":              {Action: ListSounds},
	} {
		got, ok := Parse(text)
		if !ok || got != want {
			t.Errorf("%q: got %+v ok %v, want %+v", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "s", "hola #s", "#x", "#sss", "#s5", "##s", "#hashtag"} {
		if got, ok := Parse(text); ok {
			t.Errorf("%q must not be a command, got %+v", text, got)
		}
	}
}

func TestParseRange(t *testing.T) {
	for text, want := range map[string]convert.Clip{
		"":          {Start: 0, Duration: 15},
		"7":         {Start: 7, Duration: 15},
		"5-12":      {Start: 5, Duration: 7},
		"0:05-0:12": {Start: 5, Duration: 7},
		"1:00-1:30": {Start: 60, Duration: 30},
		"1.5-3":     {Start: 1.5, Duration: 1.5},
	} {
		got, err := ParseRange(text, 15, 30)
		if err != nil || got != want {
			t.Errorf("%q: got %+v %v, want %+v", text, got, err, want)
		}
	}
	for _, text := range []string{"abc", "12-5", "0-31", "5-", "-5", "1:2:3"} {
		if _, err := ParseRange(text, 15, 30); err == nil {
			t.Errorf("%q must be refused", text)
		}
	}
}

func TestSoundName(t *testing.T) {
	for text, want := range map[string]string{"Jajá fuerte": "jaja-fuerte", "  risa  ": "risa", "a_b-c": "a_b-c", "¡Olé!": "ole"} {
		if got, err := SoundName(text); err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", text, got, err, want)
		}
	}
	for _, text := range []string{"", "!!!", "../..", strings.Repeat("a", 33)} {
		if got, err := SoundName(text); err == nil {
			t.Errorf("%q must be refused, got %q", text, got)
		}
	}
}

// chat is a fake chat that records what the runner sent.
type chat struct {
	key       string
	media     convert.Input
	mediaErr  error
	reactions []string
	stickers  [][]byte
	sounds    [][]byte // sound sticker sounds
	voices    [][]byte
	texts     []string
	sendErr   error
}

func (c *chat) Key() string { return c.key }
func (c *chat) Media(context.Context) (convert.Input, error) {
	return c.media, c.mediaErr
}

func (c *chat) SendSticker(_ context.Context, webp []byte) error {
	c.stickers = append(c.stickers, webp)
	return c.sendErr
}

func (c *chat) SendSoundSticker(_ context.Context, webp, ogg []byte) error {
	c.stickers, c.sounds = append(c.stickers, webp), append(c.sounds, ogg)
	return c.sendErr
}

func (c *chat) SendVoice(_ context.Context, ogg []byte) error {
	c.voices = append(c.voices, ogg)
	return c.sendErr
}

func (c *chat) SendText(_ context.Context, text string) error {
	c.texts = append(c.texts, text)
	return c.sendErr
}

func (c *chat) React(_ context.Context, emoji string) error {
	c.reactions = append(c.reactions, emoji)
	return nil
}

// conv is a fake converter.
type conv struct {
	streams   []string
	err       error
	clip      convert.Clip
	music     bool
	visual    convert.Input
	sound     convert.Input
	same      bool
	converted int
	soundErr  error // fails SoundSticker only
}

func (c *conv) Sticker(_ context.Context, src convert.Input) ([]byte, error) {
	c.converted++
	return []byte("webp:" + string(src.Data)), c.err
}

func (c *conv) Audio(_ context.Context, src convert.Input, clip convert.Clip, music bool) ([]byte, error) {
	c.converted++
	c.clip, c.music = clip, music
	return []byte("ogg:" + string(src.Data)), c.err
}

func (c *conv) Streams(context.Context, convert.Input) ([]string, error) { return c.streams, c.err }

func (c *conv) SoundSticker(_ context.Context, visual, sound convert.Input, clip convert.Clip, same bool) (convert.SoundSticker, error) {
	c.converted++
	c.visual, c.sound, c.clip, c.same = visual, sound, clip, same
	if c.soundErr != nil {
		return convert.SoundSticker{}, c.soundErr
	}
	return convert.SoundSticker{WebP: []byte("webp:" + string(visual.Data)), Ogg: []byte("ogg:" + string(sound.Data))}, c.err
}

var now = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func runner(t *testing.T, c convert.Converter) (*Runner, *time.Time) {
	t.Helper()
	clock := now
	return New(c, filepath.Join(t.TempDir(), "sounds"), func() time.Time { return clock }), &clock
}

func TestStickerReactsWhileWorkingAndClearsAfter(t *testing.T) {
	r, _ := runner(t, &conv{})
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("pic"), Suffix: ".jpg"}}
	if err := r.Run(context.Background(), Command{Action: Sticker}, c); err != nil {
		t.Fatal(err)
	}
	if len(c.stickers) != 1 || string(c.stickers[0]) != "webp:pic" || !slices.Equal(c.reactions, []string{"⏳", ""}) {
		t.Fatalf("stickers %q reactions %q", c.stickers, c.reactions)
	}
}

func TestFailuresReactWithACross(t *testing.T) {
	r, _ := runner(t, &conv{err: convert.Errorf("the video doesn't fit")})
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("vid"), Suffix: ".mp4"}}
	err := r.Run(context.Background(), Command{Action: Sticker}, c)
	if err == nil || !slices.Equal(c.reactions, []string{"⏳", "❌"}) || len(c.stickers) != 0 {
		t.Fatalf("err %v reactions %q", err, c.reactions)
	}
	c = &chat{key: "1/chat", mediaErr: errors.New("no media")}
	if err := r.Run(context.Background(), Command{Action: Voice}, c); err == nil || !slices.Equal(c.reactions, []string{"⏳", "❌"}) {
		t.Fatalf("err %v reactions %q", err, c.reactions)
	}
	r, _ = runner(t, &conv{})
	c = &chat{key: "1/chat", media: convert.Input{Data: []byte("pic"), Suffix: ".jpg"}, sendErr: errors.New("not delivered")}
	if err := r.Run(context.Background(), Command{Action: Sticker}, c); err == nil || c.reactions[len(c.reactions)-1] != "❌" {
		t.Fatalf("a failed send: err %v reactions %q", err, c.reactions)
	}
}

func TestVoiceCutsTheRequestedPart(t *testing.T) {
	cv := &conv{}
	r, _ := runner(t, cv)
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("vid"), Suffix: ".mp4"}}
	if err := r.Run(context.Background(), Command{Action: Voice, Args: "5-12"}, c); err != nil {
		t.Fatal(err)
	}
	if cv.clip != (convert.Clip{Start: 5, Duration: 7}) || cv.music || len(c.voices) != 1 || string(c.voices[0]) != "ogg:vid" {
		t.Fatalf("clip %+v voices %q", cv.clip, c.voices)
	}
	if err := r.Run(context.Background(), Command{Action: Voice, Args: "nonsense"}, c); err == nil {
		t.Fatal("a bad range must fail")
	}
}

func TestSoundsAreSavedListedAndPlayed(t *testing.T) {
	cv := &conv{}
	r, _ := runner(t, cv)
	ctx := context.Background()
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("laugh"), Suffix: ".ogg"}}

	list := &chat{key: "1/chat"}
	if err := r.Run(ctx, Command{Action: ListSounds}, list); err != nil || len(list.texts) != 1 || !strings.Contains(list.texts[0], "No hay sonidos") {
		t.Fatalf("empty list: %v %q", err, list.texts)
	}
	if err := r.Run(ctx, Command{Action: SaveSound, Args: "Risa fuerte 2-4"}, c); err != nil {
		t.Fatal(err)
	}
	if cv.clip != (convert.Clip{Start: 2, Duration: 2}) || !slices.Equal(c.reactions, []string{"⏳", "✅"}) {
		t.Fatalf("clip %+v reactions %q", cv.clip, c.reactions)
	}
	if err := r.Run(ctx, Command{Action: SaveSound, Args: "aplausos"}, c); err != nil {
		t.Fatal(err)
	}
	if cv.clip != (convert.Clip{Start: 0, Duration: 15}) {
		t.Fatalf("default clip %+v", cv.clip)
	}
	list = &chat{key: "1/chat"}
	if err := r.Run(ctx, Command{Action: ListSounds}, list); err != nil || len(list.texts) != 1 || !strings.Contains(list.texts[0], "aplausos, risa-fuerte") {
		t.Fatalf("list: %v %q", err, list.texts)
	}
	if list.reactions != nil {
		t.Fatalf("listing is quick and doesn't react: %q", list.reactions)
	}

	play := &chat{key: "1/chat"}
	if err := r.Run(ctx, Command{Action: PlaySound, Args: "risa fuerte"}, play); err != nil || len(play.voices) != 1 || string(play.voices[0]) != "ogg:laugh" {
		t.Fatalf("play: %v %q", err, play.voices)
	}
	if err := r.Run(ctx, Command{Action: PlaySound, Args: "nope"}, play); err == nil || play.reactions[len(play.reactions)-1] != "❌" {
		t.Fatalf("an unknown sound must fail: %v %q", err, play.reactions)
	}
	info, err := os.Stat(filepath.Join(r.sounds, "risa-fuerte.ogg"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved file %v %v", info, err)
	}
	if err := r.Run(ctx, Command{Action: SaveSound, Args: ""}, c); err == nil {
		t.Fatal("a sound needs a name")
	}
}

func TestSoundStickerFromAVideoWithSound(t *testing.T) {
	cv := &conv{streams: []string{"video", "audio"}}
	r, _ := runner(t, cv)
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("vid"), Suffix: ".mp4"}}
	if err := r.Run(context.Background(), Command{Action: SoundSticker, Args: "2-6"}, c); err != nil {
		t.Fatal(err)
	}
	if !cv.same || cv.clip != (convert.Clip{Start: 2, Duration: 4}) || len(c.sounds) != 1 || string(c.stickers[0]) != "webp:vid" {
		t.Fatalf("same %v clip %+v sent %q/%q", cv.same, cv.clip, c.stickers, c.sounds)
	}
	if err := r.Run(context.Background(), Command{Action: SoundSticker, Args: "0-11"}, c); err == nil {
		t.Fatal("sound stickers are at most 10 seconds")
	}
}

func TestSoundStickerAsksForASoundForAPicture(t *testing.T) {
	cv := &conv{}
	r, clock := runner(t, cv)
	ctx := context.Background()
	pic := &chat{key: "1/chat", media: convert.Input{Data: []byte("pic"), Suffix: ".jpg"}}
	if err := r.Run(ctx, Command{Action: SoundSticker}, pic); err != nil {
		t.Fatal(err)
	}
	if len(pic.texts) != 1 || !strings.Contains(pic.texts[0], "#ss") || len(pic.stickers) != 0 || cv.converted != 0 {
		t.Fatalf("texts %q stickers %d", pic.texts, len(pic.stickers))
	}

	cv.streams = []string{"audio"}
	other := &chat{key: "1/other", media: convert.Input{Data: []byte("voice"), Suffix: ".ogg"}}
	if err := r.Run(ctx, Command{Action: SoundSticker}, other); err == nil {
		t.Fatal("a sound in another chat must not complete this chat's picture")
	}

	voice := &chat{key: "1/chat", media: convert.Input{Data: []byte("voice"), Suffix: ".ogg"}}
	if err := r.Run(ctx, Command{Action: SoundSticker}, voice); err != nil {
		t.Fatal(err)
	}
	if cv.same || string(cv.visual.Data) != "pic" || string(cv.sound.Data) != "voice" || cv.clip != (convert.Clip{Duration: 6}) {
		t.Fatalf("visual %q sound %q same %v clip %+v", cv.visual.Data, cv.sound.Data, cv.same, cv.clip)
	}
	if len(voice.stickers) != 1 || len(voice.sounds) != 1 {
		t.Fatalf("sent %d stickers", len(voice.stickers))
	}
	if err := r.Run(ctx, Command{Action: SoundSticker}, voice); err == nil {
		t.Fatal("the picture is used once")
	}

	// A picture waits five minutes for its sound.
	cv.streams = nil
	if err := r.Run(ctx, Command{Action: SoundSticker}, pic); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(6 * time.Minute)
	cv.streams = []string{"audio"}
	if err := r.Run(ctx, Command{Action: SoundSticker}, voice); err == nil {
		t.Fatal("an expired picture must not be used")
	}
}

func TestSoundStickerKeepsThePictureWhenTheSoundFails(t *testing.T) {
	cv := &conv{}
	r, _ := runner(t, cv)
	ctx := context.Background()
	pic := &chat{key: "1/chat", media: convert.Input{Data: []byte("pic"), Suffix: ".png"}}
	if err := r.Run(ctx, Command{Action: SoundSticker}, pic); err != nil {
		t.Fatal(err)
	}
	cv.streams, cv.err = []string{"audio"}, convert.Errorf("that message has no audio to cut")
	voice := &chat{key: "1/chat", media: convert.Input{Data: []byte("voice"), Suffix: ".ogg"}}
	if err := r.Run(ctx, Command{Action: SoundSticker}, voice); err == nil {
		t.Fatal("the conversion failed")
	}
	cv.err = nil
	if err := r.Run(ctx, Command{Action: SoundSticker}, voice); err != nil {
		t.Fatalf("the picture must wait for another sound: %v", err)
	}
}

func TestSilentVideoWaitsForASound(t *testing.T) {
	cv := &conv{streams: []string{"video"}}
	r, _ := runner(t, cv)
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("gif"), Suffix: ".mp4"}}
	if err := r.Run(context.Background(), Command{Action: SoundSticker}, c); err != nil || len(c.texts) != 1 {
		t.Fatalf("err %v texts %q", err, c.texts)
	}
}

func TestFailuresNameTheFilesForTheLog(t *testing.T) {
	cv := &conv{err: convert.Errorf("the conversion took too long")}
	r, _ := runner(t, cv)
	ctx := context.Background()
	c := &chat{key: "1/chat", media: convert.Input{Data: []byte("RIFF"), Suffix: ".webp", Origin: "sticker image/webp"}}
	err := r.Run(ctx, Command{Action: Sticker}, c)
	var userErr *convert.Error
	if err == nil || !errors.As(err, &userErr) {
		t.Fatalf("err %v must stay a conversion error", err)
	}
	for _, want := range []string{"took too long", "file: sticker image/webp", ".webp"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err, want)
		}
	}

	cv.err = nil
	pic := &chat{key: "1/chat", media: convert.Input{Data: []byte("pic"), Suffix: ".jpg", Origin: "image image/jpeg"}}
	if err := r.Run(ctx, Command{Action: SoundSticker}, pic); err != nil {
		t.Fatal(err)
	}
	cv.streams, cv.soundErr = []string{"audio"}, convert.Errorf("the conversion took too long")
	voice := &chat{key: "1/chat", media: convert.Input{Data: []byte("OggS"), Suffix: ".ogg", Origin: "audio voice note"}}
	err = r.Run(ctx, Command{Action: SoundSticker}, voice)
	for _, want := range []string{"picture: image image/jpeg", "sound: audio voice note", "kind audio"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v lacks %q", err, want)
		}
	}
}

func TestUnknownAction(t *testing.T) {
	r, _ := runner(t, &conv{})
	c := &chat{key: "1/chat"}
	if err := r.Run(context.Background(), Command{Action: "launch_rockets"}, c); err == nil || !slices.Equal(c.reactions, []string{"❌"}) {
		t.Fatalf("err %v reactions %q", err, c.reactions)
	}
}
