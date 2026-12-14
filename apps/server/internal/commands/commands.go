// Package commands runs the owner's own "#" commands typed in WhatsApp: stickers, sound stickers and voice clips.
//
// It is the one exception to Fidus reading sources without writing to them: a command sends a sticker, a voice
// note, the list of saved sounds or a reaction, only into the chat where it was typed, and only when the owner
// typed it (see whatsapp.Manager). No agent and no model can reach it.
//
//	#s               the replied-to (or captioned) photo, GIF or video as a sticker
//	#ss, #ss 2-6     a video with sound → its own sound sticker; a picture, GIF or silent video → asks for a
//	                 sound, and the next #ss on an audio, voice note or video in that chat (within 5 min)
//	                 completes it
//	#a, #a 5-12      the replied-to audio or video as a voice note
//	#k name [5-12]   keep the replied-to audio as a sound called name
//	#p name          send a kept sound as a voice note; #p alone lists them
//
// Progress shows as reactions on the command message: ⏳ while working, ❌ on failure, ✅ when a sound is kept.
package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/Gabo-div/n8n-assistant/server/internal/convert"
)

type Action string

const (
	Sticker      Action = "sticker"
	SoundSticker Action = "sound_sticker"
	Voice        Action = "voice"
	SaveSound    Action = "save_sound"
	PlaySound    Action = "play_sound"
	ListSounds   Action = "list_sounds"
)

const (
	defaultClipSeconds  = 15
	maxClipSeconds      = 30
	soundStickerSeconds = 6
	soundStickerMax     = 10
	pendingFor          = 5 * time.Minute
	maxNameLength       = 32
)

const (
	askForSound = "🔊 Ahora responde #ss a un audio, una nota de voz o un video con sonido (tienes 5 minutos)."
	noSounds    = "🔊 No hay sonidos guardados todavía. Responde a un audio o video con #k nombre."
)

var letters = map[string]Action{"s": Sticker, "ss": SoundSticker, "a": Voice, "k": SaveSound, "p": PlaySound}

var commandPattern = regexp.MustCompile(`(?is)^#([a-z]{1,2})(?:\s+(.*))?$`)

type Command struct {
	Action Action
	Args   string
}

// Parse reads "#<letters> [args]"; anything else, including an unknown letter, is not a command.
func Parse(text string) (Command, bool) {
	m := commandPattern.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return Command{}, false
	}
	action, ok := letters[strings.ToLower(m[1])]
	if !ok {
		return Command{}, false
	}
	args := strings.TrimSpace(m[2])
	if action == PlaySound && args == "" {
		action = ListSounds
	}
	return Command{Action: action, Args: args}, true
}

var timePattern = regexp.MustCompile(`^(?:(\d+):)?(\d+(?:\.\d+)?)$`)

func seconds(text string) (float64, error) {
	m := timePattern.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return 0, convert.Errorf("not a time: %q (use 5, 1.5 or 0:05)", text)
	}
	minutes := 0
	if m[1] != "" {
		minutes, _ = strconv.Atoi(m[1])
	}
	s, _ := strconv.ParseFloat(m[2], 64)
	return float64(minutes*60) + s, nil
}

// ParseRange reads "" (the first def seconds), "7" (def seconds from 0:07) or "5-12" / "0:05-0:12" (that part).
func ParseRange(text string, def, maximum float64) (convert.Clip, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return convert.Clip{Duration: def}, nil
	}
	startText, endText, isRange := strings.Cut(text, "-")
	start, err := seconds(startText)
	if err != nil {
		return convert.Clip{}, err
	}
	if !isRange {
		return convert.Clip{Start: start, Duration: def}, nil
	}
	end, err := seconds(endText)
	if err != nil {
		return convert.Clip{}, err
	}
	if end <= start {
		return convert.Clip{}, convert.Errorf("the end must be after the start: %q", text)
	}
	if end-start > maximum {
		return convert.Clip{}, convert.Errorf("clips can be at most %g seconds", maximum)
	}
	return convert.Clip{Start: start, Duration: end - start}, nil
}

// SoundName makes a safe file name: "Jajá fuerte" → "jaja-fuerte".
func SoundName(text string) (string, error) {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(strings.TrimSpace(text))) {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune('-')
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_'):
			b.WriteRune(r)
		}
	}
	name := strings.Trim(b.String(), "-_")
	if name == "" {
		return "", convert.Errorf("give the sound a name, e.g. #k risa")
	}
	if len(name) > maxNameLength {
		return "", convert.Errorf("sound names can be at most %d characters", maxNameLength)
	}
	return name, nil
}

// Chat is where a command was typed. Every send goes back into that chat.
type Chat interface {
	// Key identifies the chat (and the account) for a sound sticker that waits for its sound.
	Key() string
	// Media downloads the replied-to message's picture, video or audio, or the command's own when it is a caption.
	Media(ctx context.Context) (convert.Input, error)
	SendSticker(ctx context.Context, webp []byte) error
	SendSoundSticker(ctx context.Context, webp, ogg []byte) error
	SendVoice(ctx context.Context, ogg []byte) error
	SendText(ctx context.Context, text string) error
	// React sets a reaction on the command message; "" removes it.
	React(ctx context.Context, emoji string) error
}

type pendingPicture struct {
	at      time.Time
	picture convert.Input
	kind    string
}

// Runner runs commands one at a time, so a small machine never converts two files at once.
type Runner struct {
	conv   convert.Converter
	sounds string
	now    func() time.Time

	run     sync.Mutex
	media   []string // what the running command works on, for the log when it fails; guarded by run
	mu      sync.Mutex
	pending map[string]pendingPicture
}

// New keeps the saved sounds in soundsDir.
func New(conv convert.Converter, soundsDir string, now func() time.Time) *Runner {
	return &Runner{conv: conv, sounds: soundsDir, now: now, pending: map[string]pendingPicture{}}
}

// slow actions convert a file and show ⏳ meanwhile.
func slow(a Action) bool { return a == Sticker || a == SoundSticker || a == Voice || a == SaveSound }

// Run does one command and reports it on the command message. The returned error is for the log.
func (r *Runner) Run(ctx context.Context, cmd Command, chat Chat) error {
	r.run.Lock()
	defer r.run.Unlock()
	r.media = nil
	if slow(cmd.Action) {
		_ = chat.React(ctx, "⏳")
	}
	done, err := r.do(ctx, cmd, chat)
	if err != nil {
		_ = chat.React(ctx, "❌")
		if len(r.media) > 0 {
			err = fmt.Errorf("%w [%s]", err, strings.Join(r.media, "; "))
		}
		return err
	}
	if done != "" || slow(cmd.Action) {
		_ = chat.React(ctx, done)
	}
	return nil
}

// note remembers a file the command works on, named by its role, for the log if the command fails.
func (r *Runner) note(role string, in convert.Input, kind string) {
	line := role + ": " + convert.Describe(in)
	if kind != "" {
		line += ", kind " + kind
	}
	r.media = append(r.media, line)
}

// do returns the reaction that marks success, if any.
func (r *Runner) do(ctx context.Context, cmd Command, chat Chat) (string, error) {
	switch cmd.Action {
	case Sticker:
		src, err := chat.Media(ctx)
		if err != nil {
			return "", err
		}
		r.note("file", src, "")
		webp, err := r.conv.Sticker(ctx, src)
		if err != nil {
			return "", err
		}
		return "", chat.SendSticker(ctx, webp)
	case Voice:
		clip, err := ParseRange(cmd.Args, defaultClipSeconds, maxClipSeconds)
		if err != nil {
			return "", err
		}
		src, err := chat.Media(ctx)
		if err != nil {
			return "", err
		}
		r.note("file", src, "")
		ogg, err := r.conv.Audio(ctx, src, clip, false)
		if err != nil {
			return "", err
		}
		return "", chat.SendVoice(ctx, ogg)
	case SaveSound:
		return "✅", r.saveSound(ctx, cmd.Args, chat)
	case PlaySound:
		name, err := SoundName(cmd.Args)
		if err != nil {
			return "", err
		}
		ogg, err := os.ReadFile(filepath.Join(r.sounds, name+".ogg")) //nolint:gosec // name is [a-z0-9_-] only
		if errors.Is(err, os.ErrNotExist) {
			return "", convert.Errorf("there is no sound called %s", name)
		}
		if err != nil {
			return "", err
		}
		return "", chat.SendVoice(ctx, ogg)
	case ListSounds:
		names, err := r.soundNames()
		if err != nil {
			return "", err
		}
		text := noSounds
		if len(names) > 0 {
			text = "🔊 Sonidos: " + strings.Join(names, ", ") + "\nEnvía #p nombre para reproducir uno."
		}
		return "", chat.SendText(ctx, text)
	case SoundSticker:
		return "", r.soundSticker(ctx, cmd.Args, chat)
	}
	return "", fmt.Errorf("unknown action %q", cmd.Action)
}

func (r *Runner) saveSound(ctx context.Context, args string, chat Chat) error {
	words := strings.Fields(args)
	clipText := ""
	if len(words) > 1 {
		if _, err := ParseRange(words[len(words)-1], defaultClipSeconds, maxClipSeconds); err == nil {
			clipText, words = words[len(words)-1], words[:len(words)-1]
		}
	}
	name, err := SoundName(strings.Join(words, " "))
	if err != nil {
		return err
	}
	clip, err := ParseRange(clipText, defaultClipSeconds, maxClipSeconds)
	if err != nil {
		return err
	}
	src, err := chat.Media(ctx)
	if err != nil {
		return err
	}
	r.note("file", src, "")
	ogg, err := r.conv.Audio(ctx, src, clip, false)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.sounds, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.sounds, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(ogg); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(r.sounds, name+".ogg"))
}

func (r *Runner) soundNames() ([]string, error) {
	entries, err := os.ReadDir(r.sounds)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".ogg"); ok && !e.IsDir() && !strings.HasPrefix(name, ".") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// kind is still, silent (a GIF or a video without sound), video (with sound) or audio.
func (r *Runner) kind(ctx context.Context, src convert.Input) (string, error) {
	if convert.IsStill(src.Suffix) {
		return "still", nil
	}
	streams, err := r.conv.Streams(ctx, src)
	if err != nil {
		return "", err
	}
	switch {
	case slices.Contains(streams, "video") && slices.Contains(streams, "audio"):
		return "video", nil
	case slices.Contains(streams, "video"):
		return "silent", nil
	case slices.Contains(streams, "audio"):
		return "audio", nil
	}
	return "", convert.Errorf("that message has no picture or sound")
}

func (r *Runner) soundSticker(ctx context.Context, args string, chat Chat) error {
	src, err := chat.Media(ctx)
	if err != nil {
		return err
	}
	kind, err := r.kind(ctx, src)
	if err != nil {
		r.note("file", src, "")
		return err
	}
	if kind == "still" || kind == "silent" {
		r.note("picture", src, kind)
		r.mu.Lock()
		r.pending[chat.Key()] = pendingPicture{at: r.now(), picture: src, kind: kind}
		r.mu.Unlock()
		return chat.SendText(ctx, askForSound)
	}
	clip, err := ParseRange(args, soundStickerSeconds, soundStickerMax)
	if err != nil {
		return err
	}
	r.mu.Lock()
	waiting, ok := r.pending[chat.Key()]
	delete(r.pending, chat.Key())
	r.mu.Unlock()
	ok = ok && r.now().Sub(waiting.at) <= pendingFor
	if !ok && kind == "audio" {
		return convert.Errorf("first reply #ss to a picture, GIF or video, then #ss to the sound")
	}
	visual := src
	if ok {
		visual = waiting.picture
		r.note("picture", visual, waiting.kind)
		r.note("sound", src, kind)
	} else {
		r.note("file", src, kind)
	}
	out, err := r.conv.SoundSticker(ctx, visual, src, clip, !ok)
	if err == nil {
		err = chat.SendSoundSticker(ctx, out.WebP, out.Ogg)
	}
	if err != nil && ok {
		// Let the owner try another sound for the same picture.
		r.mu.Lock()
		r.pending[chat.Key()] = waiting
		r.mu.Unlock()
	}
	return err
}
