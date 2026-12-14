package whatsapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/Gabo-div/n8n-assistant/server/internal/commands"
	"github.com/Gabo-div/n8n-assistant/server/internal/convert"
	"github.com/Gabo-div/n8n-assistant/server/internal/inbox"
	"github.com/Gabo-div/n8n-assistant/server/internal/secretbox"
	"github.com/Gabo-div/n8n-assistant/server/internal/sources"
	"github.com/Gabo-div/n8n-assistant/server/internal/testutil"
)

func TestOnlyTheOwnersFreshCommandsRun(t *testing.T) {
	person := types.NewJID("5491100000000", types.DefaultUserServer)
	group := types.NewJID("1203630000", types.GroupServer)
	now := sent.Add(time.Minute)

	cmd, ok := commandFor(event(person, true, text("#s")), now)
	if !ok || cmd.Action != commands.Sticker {
		t.Fatalf("the owner's #s: %+v %v", cmd, ok)
	}
	if _, ok := commandFor(event(group, true, text("#a 5-12")), now); !ok {
		t.Fatal("commands work in groups too")
	}
	caption := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("#s")}}
	if _, ok := commandFor(event(person, true, caption), now); !ok {
		t.Fatal("a captioned photo is a command")
	}
	if _, ok := commandFor(event(person, false, text("#s")), now); ok {
		t.Fatal("another person's # message must never run")
	}
	if _, ok := commandFor(event(person, true, text("#s")), sent.Add(time.Hour)); ok {
		t.Fatal("a command delivered late, after a restart, must not run")
	}
	if _, ok := commandFor(event(person, true, text("let's meet #s")), now); ok {
		t.Fatal("only messages that start with the command")
	}
	edited := event(person, true, text("#s"))
	edited.IsEdit = true
	if _, ok := commandFor(edited, now); ok {
		t.Fatal("an edit is not a new command")
	}
	for _, chat := range []types.JID{types.NewJID("status", types.BroadcastServer), types.NewJID("1203", types.NewsletterServer)} {
		if _, ok := commandFor(event(chat, true, text("#s")), now); ok {
			t.Fatalf("no commands in %s", chat.Server)
		}
	}
}

func TestCommandMediaUsesTheRepliedToMessage(t *testing.T) {
	video := &waE2E.VideoMessage{Mimetype: proto.String("video/mp4"), FileLength: proto.Uint64(1000)}
	reply := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("#s"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("Q1"), QuotedMessage: &waE2E.Message{VideoMessage: video}},
	}}
	d, suffix, err := commandMedia(reply)
	if err != nil || d != video || suffix != ".mp4" {
		t.Fatalf("got %v %q %v", d, suffix, err)
	}
	own := &waE2E.ImageMessage{Mimetype: proto.String("image/png"), Caption: proto.String("#s")}
	if d, suffix, err := commandMedia(&waE2E.Message{ImageMessage: own}); err != nil || d != own || suffix != ".png" {
		t.Fatalf("captioned photo: %v %q %v", d, suffix, err)
	}
	if _, _, err := commandMedia(text("#s")); err == nil {
		t.Fatal("a bare #s has no media")
	}
	big := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{FileLength: proto.Uint64(convert.MaxSourceBytes + 1)}}
	if _, _, err := commandMedia(big); err == nil {
		t.Fatal("a file over the limit must not be downloaded")
	}
}

func TestMediaSuffixes(t *testing.T) {
	for _, c := range []struct {
		m    *waE2E.Message
		want string
	}{
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}, ".jpg"},
		{&waE2E.Message{VideoMessage: &waE2E.VideoMessage{GifPlayback: proto.Bool(true)}}, ".mp4"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg; codecs=opus")}}, ".ogg"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/mpeg")}}, ".mp3"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/mp4")}}, ".m4a"},
		{&waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp")}}, ".webp"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String("video/quicktime")}}, ".mov"},
	} {
		if _, got, err := commandMedia(c.m); err != nil || got != c.want {
			t.Errorf("%v: %q %v, want %q", c.m, got, err, c.want)
		}
	}
	if _, _, err := commandMedia(&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String("application/pdf")}}); err == nil {
		t.Fatal("a PDF can't become a sticker")
	}
}

func TestMediaOriginSaysWhatWhatsAppSent(t *testing.T) {
	for _, c := range []struct {
		m    *waE2E.Message
		want string
	}{
		{&waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp"), Width: proto.Uint32(512),
			Height: proto.Uint32(512), FileLength: proto.Uint64(30000)}}, "sticker image/webp 512x512 30000 B, not animated"},
		{&waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("application/was"), IsAnimated: proto.Bool(true),
			IsLottie: proto.Bool(true)}}, "sticker application/was, animated, lottie"},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}, "image image/jpeg"},
		{&waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4"), GifPlayback: proto.Bool(true),
			Seconds: proto.Uint32(3)}}, "video video/mp4 3 s, gif"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg; codecs=opus"), PTT: proto.Bool(true)}},
			"audio audio/ogg; codecs=opus, voice note"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String("video/quicktime"), FileName: proto.String("a.mov")}},
			"document video/quicktime a.mov"},
	} {
		if got := mediaOrigin(c.m); got != c.want {
			t.Errorf("mediaOrigin = %q, want %q", got, c.want)
		}
	}
	reply := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("#ss"),
		ContextInfo: &waE2E.ContextInfo{QuotedMessage: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}}}}}
	if got := mediaOrigin(reply); got != "image image/png" {
		t.Errorf("reply: %q", got)
	}
}

// animatedWebP is the start of an extended WebP with the animation flag and a 512x512 canvas.
func animatedWebP() []byte {
	data := []byte("RIFF\x00\x00\x00\x00WEBPVP8X")
	data = binary.LittleEndian.AppendUint32(data, 10)
	return append(data, 0x02, 0, 0, 0, 0xff, 0x01, 0, 0xff, 0x01, 0)
}

func TestStickerMessages(t *testing.T) {
	up := whatsmeow.UploadResponse{URL: "https://mmg/x", DirectPath: "/v/x", MediaKey: []byte("k"), FileSHA256: []byte("s"), FileEncSHA256: []byte("e"), FileLength: 42}
	s := stickerMessage(up, animatedWebP())
	if s.GetMimetype() != "image/webp" || s.GetURL() != up.URL || s.GetDirectPath() != up.DirectPath || s.GetFileLength() != 42 {
		t.Fatalf("sticker %v", s)
	}
	if !s.GetIsAnimated() || s.GetWidth() != 512 || s.GetHeight() != 512 {
		t.Fatalf("animation %v %dx%d", s.GetIsAnimated(), s.GetWidth(), s.GetHeight())
	}

	audio := whatsmeow.UploadResponse{URL: "https://mmg/a", DirectPath: "/v/a", FileLength: 7}
	msg := soundStickerMessage(up, animatedWebP(), audio, 3)
	inner := msg.GetAudioStickerMessage().GetMessage().GetStickerMessage()
	a := inner.GetAudioMessage()
	if inner == nil || a == nil || a.GetURL() != audio.URL || a.GetSeconds() != 3 || a.GetPTT() || a.GetMimetype() != "audio/ogg; codecs=opus" {
		t.Fatalf("sound sticker %v", msg)
	}
	if !inner.GetIsAnimated() || inner.GetEmojis() != "🔊" || inner.GetStickerSentTS() == 0 {
		t.Fatalf("sound sticker fields %v", inner)
	}

	v := voiceMessage(audio, 0.4)
	if !v.GetPTT() || v.GetSeconds() != 1 || v.GetMimetype() != "audio/ogg; codecs=opus" || v.GetURL() != audio.URL {
		t.Fatalf("voice %v", v)
	}
}

func TestCommandsRunOnceEach(t *testing.T) {
	m := &Manager{}
	if m.CommandsOn() {
		t.Fatal("commands are off until WithCommands")
	}
	m.WithCommands(commands.New(nil, t.TempDir(), time.Now), func() time.Time { return sent })
	if !m.CommandsOn() {
		t.Fatal("commands are on after WithCommands")
	}
	if !m.firstRun("ABC") || m.firstRun("ABC") || !m.firstRun("DEF") {
		t.Fatal("a redelivered command must not run twice")
	}
}

func TestASourceOptedOutOfCommandsReadsThemAsMessages(t *testing.T) {
	conn := testutil.DB(t)
	clock := testutil.NewClock()
	box, _ := secretbox.New(bytes.Repeat([]byte{3}, secretbox.KeySize))
	srcs := sources.NewStore(conn, clock.Now)
	ctx := context.Background()
	on, _ := srcs.Create(ctx, sources.New{Name: "Phone", Kind: sources.KindWhatsApp})
	off, _ := srcs.Create(ctx, sources.New{Name: "Work phone", Kind: sources.KindWhatsApp, Commands: proto.Bool(false)})
	m, err := NewManager(filepath.Join(t.TempDir(), "whatsapp.db"), srcs, box, inbox.NewStore(conn, clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	evt := event(types.NewJID("5491100000000", types.DefaultUserServer), true, text("#s"))
	now := func() time.Time { return sent.Add(time.Minute) }

	if _, ok := m.command(ctx, on.ID, evt); ok {
		t.Fatal("without the converter nothing answers")
	}
	m.WithCommands(commands.New(convert.Client{}, t.TempDir(), now), now)
	if cmd, ok := m.command(ctx, on.ID, evt); !ok || cmd.Action != commands.Sticker {
		t.Fatalf("on: %+v %v", cmd, ok)
	}
	if _, ok := m.command(ctx, off.ID, evt); ok {
		t.Fatal("a source the owner opted out must not answer")
	}
	if _, ok := m.command(ctx, 999, evt); ok {
		t.Fatal("an unknown source must not answer")
	}
}
