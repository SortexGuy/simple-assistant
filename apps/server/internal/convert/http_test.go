package convert

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fake records what reached it and answers with fixed bytes.
type fake struct {
	got    []Input
	clip   Clip
	music  bool
	same   bool
	err    error
	slow   bool
	active atomic.Int32
	peak   atomic.Int32
}

func (f *fake) Sticker(_ context.Context, src Input) ([]byte, error) {
	if f.slow {
		n := f.active.Add(1)
		if n > f.peak.Load() {
			f.peak.Store(n)
		}
		time.Sleep(20 * time.Millisecond)
		f.active.Add(-1)
		return []byte("webp"), nil
	}
	f.got = append(f.got, src)
	return []byte("webp"), f.err
}

func (f *fake) Audio(_ context.Context, src Input, clip Clip, music bool) ([]byte, error) {
	f.got, f.clip, f.music = append(f.got, src), clip, music
	return []byte("ogg"), f.err
}

func (f *fake) Streams(_ context.Context, src Input) ([]string, error) {
	f.got = append(f.got, src)
	return []string{"video", "audio"}, f.err
}

func (f *fake) SoundSticker(_ context.Context, visual, sound Input, clip Clip, same bool) (SoundSticker, error) {
	f.got, f.clip, f.same = append(f.got, visual, sound), clip, same
	return SoundSticker{WebP: []byte("webp"), Ogg: []byte("ogg")}, f.err
}

func serve(t *testing.T, c Converter) Client {
	t.Helper()
	srv := httptest.NewServer(Handler(c))
	t.Cleanup(srv.Close)
	return Client{URL: srv.URL + "/", HTTP: srv.Client()}
}

func TestClientAndHandlerCarryEveryConversion(t *testing.T) {
	f := &fake{}
	c := serve(t, f)
	ctx := context.Background()

	if out, err := c.Sticker(ctx, Input{Data: []byte("jpg"), Suffix: ".JPG"}); err != nil || string(out) != "webp" {
		t.Fatalf("sticker %q %v", out, err)
	}
	if f.got[0].Suffix != ".jpg" || string(f.got[0].Data) != "jpg" {
		t.Fatalf("input %+v", f.got[0])
	}
	if out, err := c.Audio(ctx, Input{Data: []byte("mp4"), Suffix: ".mp4"}, Clip{Start: 1.5, Duration: 7}, true); err != nil || string(out) != "ogg" {
		t.Fatalf("audio %q %v", out, err)
	}
	if f.clip != (Clip{Start: 1.5, Duration: 7}) || !f.music {
		t.Fatalf("clip %+v music %v", f.clip, f.music)
	}
	if s, err := c.Streams(ctx, Input{Data: []byte("mp4"), Suffix: ".mp4"}); err != nil || !slices.Equal(s, []string{"video", "audio"}) {
		t.Fatalf("streams %v %v", s, err)
	}
	ss, err := c.SoundSticker(ctx, Input{Data: []byte("png"), Suffix: ".png"}, Input{Data: []byte("ogg"), Suffix: ".ogg"}, Clip{Duration: 6}, true)
	if err != nil || string(ss.WebP) != "webp" || string(ss.Ogg) != "ogg" {
		t.Fatalf("sound sticker %+v %v", ss, err)
	}
	if !f.same || f.got[len(f.got)-2].Suffix != ".png" || f.got[len(f.got)-1].Suffix != ".ogg" {
		t.Fatalf("sound sticker inputs %+v same %v", f.got, f.same)
	}
}

func TestUserErrorsCrossTheWireAsUserErrors(t *testing.T) {
	c := serve(t, &fake{err: Errorf("the video doesn't fit")})
	_, err := c.Sticker(context.Background(), Input{Data: []byte("x"), Suffix: ".mp4"})
	var e *Error
	if !errors.As(err, &e) || e.Error() != "the video doesn't fit" {
		t.Fatalf("got %v", err)
	}
	c = serve(t, &fake{err: errors.New("disk full")})
	_, err = c.Sticker(context.Background(), Input{Data: []byte("x"), Suffix: ".mp4"})
	if err == nil || errors.As(err, &e) || strings.Contains(err.Error(), "disk full") {
		t.Fatalf("internal errors stay generic and are not the owner's to fix: %v", err)
	}
}

func TestHandlerRejectsBadRequests(t *testing.T) {
	h := Handler(&fake{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sticker", strings.NewReader("not multipart")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	c := serve(t, &fake{})
	if _, err := c.post(context.Background(), "/audio", []part{{"file", Input{Data: []byte("x"), Suffix: ".ogg"}}}, map[string]string{"start": "0", "duration": "999"}); err == nil {
		t.Fatal("a clip longer than a minute must be refused")
	}
	if _, err := c.post(context.Background(), "/sticker", nil, nil); err == nil {
		t.Fatal("a request without a file must be refused")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("healthz %d %q", rec.Code, rec.Body.String())
	}
}

func TestConversionsRunOneAtATime(t *testing.T) {
	f := &fake{slow: true}
	c := serve(t, f)
	done := make(chan error, 3)
	for range 3 {
		go func() {
			_, err := c.Sticker(context.Background(), Input{Data: []byte("x"), Suffix: ".jpg"})
			done <- err
		}()
	}
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if f.peak.Load() != 1 {
		t.Fatalf("%d conversions ran at once", f.peak.Load())
	}
}

func TestUnreachableConverter(t *testing.T) {
	c := Client{URL: "http://127.0.0.1:1", HTTP: &http.Client{Timeout: time.Second}}
	if _, err := c.Sticker(context.Background(), Input{Data: []byte("x"), Suffix: ".jpg"}); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("got %v", err)
	}
}
