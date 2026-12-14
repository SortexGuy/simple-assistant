package whatsapp

// The owner's own "#" commands (internal/commands): the one place this package sends anything.
//
// A command runs only when the owner typed it, in a person's chat or a group, within the last few minutes; it
// answers only into that chat. Messages from anyone else never get here, and no agent or model can call it.

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/Gabo-div/n8n-assistant/server/internal/commands"
	"github.com/Gabo-div/n8n-assistant/server/internal/convert"
)

// maxCommandAge skips commands WhatsApp delivers late, for example after Fidus was down for a while.
const maxCommandAge = 10 * time.Minute

// WithCommands turns the owner's "#" commands on; without it the package stays read-only.
func (m *Manager) WithCommands(r *commands.Runner, now func() time.Time) *Manager {
	m.commands, m.now = r, now
	m.ran = map[string]time.Time{}
	return m
}

// CommandsOn tells whether the owner's "#" commands are answered.
func (m *Manager) CommandsOn() bool { return m.commands != nil }

// commandFor returns the owner's command in evt when it should run now.
func commandFor(evt *events.Message, now time.Time) (commands.Command, bool) {
	if !evt.Info.IsFromMe || evt.IsEdit {
		return commands.Command{}, false
	}
	switch evt.Info.Chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
	default:
		return commands.Command{}, false
	}
	if now.Sub(evt.Info.Timestamp) > maxCommandAge {
		return commands.Command{}, false
	}
	return commands.Parse(body(evt.Message))
}

// command returns the owner's command in evt when this source answers commands: they are set up and the owner
// did not opt the source out. Otherwise a "#" message is read like any other.
func (m *Manager) command(ctx context.Context, source int64, evt *events.Message) (commands.Command, bool) {
	if m.commands == nil {
		return commands.Command{}, false
	}
	cmd, ok := commandFor(evt, m.now())
	if !ok {
		return commands.Command{}, false
	}
	on, err := m.sources.AnswersCommands(ctx, source)
	if err != nil {
		slog.Warn("whatsapp: read whether the source answers commands", "source", source, "err", err)
		return commands.Command{}, false
	}
	return cmd, on
}

// firstRun tells whether a command message has not run yet; WhatsApp may deliver a message twice.
func (m *Manager) firstRun(id types.MessageID) bool {
	m.ranMu.Lock()
	defer m.ranMu.Unlock()
	now := m.now()
	for k, at := range m.ran {
		if now.Sub(at) > time.Hour {
			delete(m.ran, k)
		}
	}
	if _, seen := m.ran[id]; seen {
		return false
	}
	m.ran[id] = now
	return true
}

func (m *Manager) runCommand(source int64, cli *whatsmeow.Client, evt *events.Message, cmd commands.Command) {
	ctx, cancel := context.WithTimeout(m.base, 10*time.Minute)
	defer cancel()
	chat := waChat{cli: cli, source: source, evt: evt}
	if err := m.commands.Run(ctx, cmd, chat); err != nil {
		slog.Warn("whatsapp: command failed", "source", source, "action", cmd.Action, "err", err)
		return
	}
	slog.Info("whatsapp: command done", "source", source, "action", cmd.Action)
}

// commandMedia is the file a command works on: the replied-to message's, or the command's own when it is the
// caption of a photo or video.
func commandMedia(m *waE2E.Message) (whatsmeow.DownloadableMessage, string, error) {
	if ci := contextInfo(m); ci != nil {
		m = ci.GetQuotedMessage()
	}
	var (
		file   whatsmeow.DownloadableMessage
		suffix string
		size   uint64
	)
	switch {
	case m.GetImageMessage() != nil:
		img := m.GetImageMessage()
		file, suffix, size = img, suffixFor(img.GetMimetype(), ".jpg"), img.GetFileLength()
	case m.GetVideoMessage() != nil:
		v := m.GetVideoMessage()
		file, suffix, size = v, suffixFor(v.GetMimetype(), ".mp4"), v.GetFileLength()
	case m.GetAudioMessage() != nil:
		a := m.GetAudioMessage()
		file, suffix, size = a, suffixFor(a.GetMimetype(), ".ogg"), a.GetFileLength()
	case m.GetStickerMessage() != nil:
		s := m.GetStickerMessage()
		file, suffix, size = s, ".webp", s.GetFileLength()
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		file, suffix, size = d, suffixFor(d.GetMimetype(), ""), d.GetFileLength()
	}
	if file == nil || suffix == "" {
		return nil, "", convert.Errorf("reply to a photo, GIF, video or audio")
	}
	if size > convert.MaxSourceBytes {
		return nil, "", convert.Errorf("that file is too big")
	}
	return file, suffix, nil
}

// mediaOrigin says what WhatsApp sent for the file a command works on, for the log when the command fails:
// "sticker image/webp 512x512 30000 B, not animated".
func mediaOrigin(m *waE2E.Message) string {
	if ci := contextInfo(m); ci != nil {
		m = ci.GetQuotedMessage()
	}
	var (
		kind, mime, name       string
		width, height, seconds uint32
		length                 uint64
		flags                  []string
	)
	switch {
	case m.GetImageMessage() != nil:
		i := m.GetImageMessage()
		kind, mime, width, height, length = "image", i.GetMimetype(), i.GetWidth(), i.GetHeight(), i.GetFileLength()
	case m.GetVideoMessage() != nil:
		v := m.GetVideoMessage()
		kind, mime, width, height, length, seconds = "video", v.GetMimetype(), v.GetWidth(), v.GetHeight(), v.GetFileLength(), v.GetSeconds()
		if v.GetGifPlayback() {
			flags = append(flags, "gif")
		}
	case m.GetAudioMessage() != nil:
		a := m.GetAudioMessage()
		kind, mime, length, seconds = "audio", a.GetMimetype(), a.GetFileLength(), a.GetSeconds()
		if a.GetPTT() {
			flags = append(flags, "voice note")
		}
	case m.GetStickerMessage() != nil:
		st := m.GetStickerMessage()
		kind, mime, width, height, length = "sticker", st.GetMimetype(), st.GetWidth(), st.GetHeight(), st.GetFileLength()
		if st.GetIsAnimated() {
			flags = append(flags, "animated")
		} else {
			flags = append(flags, "not animated")
		}
		if st.GetIsLottie() {
			flags = append(flags, "lottie")
		}
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		kind, mime, name, length = "document", d.GetMimetype(), d.GetFileName(), d.GetFileLength()
	default:
		return "no media"
	}
	out := kind + " " + mime
	if width > 0 && height > 0 {
		out += fmt.Sprintf(" %dx%d", width, height)
	}
	if length > 0 {
		out += fmt.Sprintf(" %d B", length)
	}
	if seconds > 0 {
		out += fmt.Sprintf(" %d s", seconds)
	}
	if name != "" {
		out += " " + name
	}
	if len(flags) > 0 {
		out += ", " + strings.Join(flags, ", ")
	}
	return out
}

var mimeSuffixes = map[string]string{
	"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp", "image/gif": ".gif",
	"video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm", "video/3gpp": ".3gp", "video/x-matroska": ".mkv",
	"audio/ogg": ".ogg", "audio/opus": ".opus", "audio/mpeg": ".mp3", "audio/mp4": ".m4a", "audio/aac": ".aac",
	"audio/wav": ".wav", "audio/x-wav": ".wav", "audio/amr": ".amr",
}

func suffixFor(mime, fallback string) string {
	base, _, _ := strings.Cut(strings.ToLower(mime), ";")
	if s, ok := mimeSuffixes[strings.TrimSpace(base)]; ok {
		return s
	}
	return fallback
}

func stickerMessage(up whatsmeow.UploadResponse, webp []byte) *waE2E.StickerMessage {
	animated, width, height := convert.WebPInfo(webp)
	s := &waE2E.StickerMessage{
		Mimetype:          proto.String("image/webp"),
		URL:               proto.String(up.URL),
		DirectPath:        proto.String(up.DirectPath),
		MediaKey:          up.MediaKey,
		FileEncSHA256:     up.FileEncSHA256,
		FileSHA256:        up.FileSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		IsAnimated:        proto.Bool(animated),
		MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
	}
	if width > 0 && height > 0 {
		s.Width, s.Height = proto.Uint32(width), proto.Uint32(height)
	}
	return s
}

func audioMessage(up whatsmeow.UploadResponse, seconds float64, ptt bool) *waE2E.AudioMessage {
	return &waE2E.AudioMessage{
		URL:               proto.String(up.URL),
		DirectPath:        proto.String(up.DirectPath),
		MediaKey:          up.MediaKey,
		FileEncSHA256:     up.FileEncSHA256,
		FileSHA256:        up.FileSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		Mimetype:          proto.String("audio/ogg; codecs=opus"),
		Seconds:           proto.Uint32(uint32(max(1, math.Round(seconds)))),
		PTT:               proto.Bool(ptt),
		MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
	}
}

func voiceMessage(up whatsmeow.UploadResponse, seconds float64) *waE2E.AudioMessage {
	return audioMessage(up, seconds, true)
}

// soundStickerMessage is a sticker with sound, the layout WhatsApp clients send since late 2026:
// audioStickerMessage → message.stickerMessage { …, audioMessage { ogg, ptt=false } }. The WebP must be animated and
// carry the sticker EXIF with "sound-sha256" (convert.FFmpeg.SoundSticker writes it).
func soundStickerMessage(sticker whatsmeow.UploadResponse, webp []byte, audio whatsmeow.UploadResponse, seconds float64) *waE2E.Message {
	s := stickerMessage(sticker, webp)
	s.IsAnimated = proto.Bool(true)
	s.StickerSentTS = proto.Int64(time.Now().UnixMilli())
	s.Premium = proto.Int32(0)
	s.Emojis = proto.String("🔊")
	s.Audio = &waE2E.StickerMessage_AudioMessage{AudioMessage: audioMessage(audio, seconds, false)}
	return &waE2E.Message{AudioStickerMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{StickerMessage: s}}}
}

// waChat is the chat a command was typed in.
type waChat struct {
	cli    *whatsmeow.Client
	source int64
	evt    *events.Message
}

var _ commands.Chat = waChat{}

func (c waChat) Key() string { return fmt.Sprintf("%d/%s", c.source, c.evt.Info.Chat.ToNonAD()) }

func (c waChat) Media(ctx context.Context) (convert.Input, error) {
	file, suffix, err := commandMedia(c.evt.Message)
	if err != nil {
		return convert.Input{}, err
	}
	data, err := c.cli.Download(ctx, file)
	if err != nil {
		slog.Warn("whatsapp: command media not downloaded", "source", c.source, "err", err)
		return convert.Input{}, convert.Errorf("couldn't download the media; it may be too old")
	}
	return convert.Input{Data: data, Suffix: suffix, Origin: mediaOrigin(c.evt.Message)}, nil
}

func (c waChat) send(ctx context.Context, msg *waE2E.Message) error {
	_, err := c.cli.SendMessage(ctx, c.evt.Info.Chat.ToNonAD(), msg)
	return err
}

func (c waChat) SendSticker(ctx context.Context, webp []byte) error {
	up, err := c.cli.Upload(ctx, webp, whatsmeow.MediaImage)
	if err != nil {
		return err
	}
	return c.send(ctx, &waE2E.Message{StickerMessage: stickerMessage(up, webp)})
}

func (c waChat) SendSoundSticker(ctx context.Context, webp, ogg []byte) error {
	sticker, err := c.cli.Upload(ctx, webp, whatsmeow.MediaImage)
	if err != nil {
		return err
	}
	audio, err := c.cli.Upload(ctx, ogg, whatsmeow.MediaAudio)
	if err != nil {
		return err
	}
	return c.send(ctx, soundStickerMessage(sticker, webp, audio, convert.OggSeconds(ogg)))
}

func (c waChat) SendVoice(ctx context.Context, ogg []byte) error {
	up, err := c.cli.Upload(ctx, ogg, whatsmeow.MediaAudio)
	if err != nil {
		return err
	}
	return c.send(ctx, &waE2E.Message{AudioMessage: voiceMessage(up, convert.OggSeconds(ogg))})
}

func (c waChat) SendText(ctx context.Context, text string) error {
	return c.send(ctx, &waE2E.Message{Conversation: proto.String(text)})
}

func (c waChat) React(ctx context.Context, emoji string) error {
	chat := c.evt.Info.Chat.ToNonAD()
	return c.send(ctx, c.cli.BuildReaction(chat, c.evt.Info.Sender, c.evt.Info.ID, emoji))
}
