package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
)

// Handler serves a Converter over HTTP for Client. It holds no secrets and reaches nothing: it only converts what
// it is sent, one conversion at a time so a small machine is never running two ffmpeg encodes at once.
//
//	POST /sticker        file                                   → image/webp
//	POST /audio          file, start, duration, music           → audio/ogg
//	POST /streams        file                                   → {"streams": [...]}
//	POST /sound-sticker  visual, sound, start, duration, same   → {"webp": base64, "ogg": base64}
//	GET  /healthz                                               → ok
//
// A conversion the owner can fix (wrong kind of file, too long, …) answers 422 with {"error": "..."}.
func Handler(c Converter) http.Handler {
	busy := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	handle := func(path string, fn func(context.Context, *multipart.Form) (string, []byte, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 2*MaxSourceBytes+(1<<20))
			// The body is capped just above, so the form can't grow past it.
			if err := r.ParseMultipartForm(8 << 20); err != nil { //nolint:gosec // bounded by MaxBytesReader
				writeError(w, http.StatusBadRequest, "the request must be multipart/form-data within the size limit")
				return
			}
			defer func() { _ = r.MultipartForm.RemoveAll() }()
			select {
			case busy <- struct{}{}:
			case <-r.Context().Done():
				return
			}
			defer func() { <-busy }()
			ctype, body, err := fn(r.Context(), r.MultipartForm)
			if err != nil {
				slog.Warn("convert: failed", "path", path, "err", err, "files", describeForm(r.MultipartForm))
			}
			var userErr *Error
			switch {
			case errors.As(err, &userErr):
				writeError(w, http.StatusUnprocessableEntity, userErr.Error())
			case err != nil:
				slog.Error("convert", "path", path, "err", err)
				writeError(w, http.StatusInternalServerError, "conversion failed")
			default:
				w.Header().Set("Content-Type", ctype)
				_, _ = w.Write(body)
			}
		})
	}
	handle("/sticker", func(ctx context.Context, f *multipart.Form) (string, []byte, error) {
		in, err := formFile(f, "file")
		if err != nil {
			return "", nil, err
		}
		out, err := c.Sticker(ctx, in)
		return "image/webp", out, err
	})
	handle("/audio", func(ctx context.Context, f *multipart.Form) (string, []byte, error) {
		in, err := formFile(f, "file")
		if err != nil {
			return "", nil, err
		}
		clip, err := formClip(f)
		if err != nil {
			return "", nil, err
		}
		out, err := c.Audio(ctx, in, clip, formValue(f, "music") == "true")
		return "audio/ogg", out, err
	})
	handle("/streams", func(ctx context.Context, f *multipart.Form) (string, []byte, error) {
		in, err := formFile(f, "file")
		if err != nil {
			return "", nil, err
		}
		streams, err := c.Streams(ctx, in)
		if err != nil {
			return "", nil, err
		}
		body, err := json.Marshal(map[string][]string{"streams": streams})
		return "application/json", body, err
	})
	handle("/sound-sticker", func(ctx context.Context, f *multipart.Form) (string, []byte, error) {
		visual, err := formFile(f, "visual")
		if err != nil {
			return "", nil, err
		}
		sound, err := formFile(f, "sound")
		if err != nil {
			return "", nil, err
		}
		clip, err := formClip(f)
		if err != nil {
			return "", nil, err
		}
		out, err := c.SoundSticker(ctx, visual, sound, clip, formValue(f, "same") == "true")
		if err != nil {
			return "", nil, err
		}
		body, err := json.Marshal(soundStickerJSON(out))
		return "application/json", body, err
	})
	return mux
}

type soundStickerJSON struct {
	WebP []byte `json:"webp"`
	Ogg  []byte `json:"ogg"`
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func formValue(f *multipart.Form, key string) string {
	if v := f.Value[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func formFile(f *multipart.Form, key string) (Input, error) {
	files := f.File[key]
	if len(files) == 0 {
		return Input{}, Errorf("missing file %q", key)
	}
	fh := files[0]
	file, err := fh.Open()
	if err != nil {
		return Input{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxSourceBytes+1))
	if err != nil {
		return Input{}, err
	}
	return Input{Data: data, Suffix: filepath.Ext(fh.Filename)}, nil
}

// describeForm says what files a failed request carried, for the log.
func describeForm(f *multipart.Form) string {
	var parts []string
	for _, key := range []string{"file", "visual", "sound"} {
		if len(f.File[key]) == 0 {
			continue
		}
		in, err := formFile(f, key)
		if err != nil {
			parts = append(parts, key+": unreadable")
			continue
		}
		parts = append(parts, key+": "+Describe(in))
	}
	return strings.Join(parts, "; ")
}

func formClip(f *multipart.Form) (Clip, error) {
	start, err1 := strconv.ParseFloat(formValue(f, "start"), 64)
	duration, err2 := strconv.ParseFloat(formValue(f, "duration"), 64)
	if err1 != nil || err2 != nil || start < 0 || duration <= 0 || duration > 60 {
		return Clip{}, Errorf("start and duration must be seconds (duration at most 60)")
	}
	return Clip{Start: start, Duration: duration}, nil
}

// Client calls a Handler, normally the converter container on the compose network.
type Client struct {
	URL  string
	HTTP *http.Client
}

var _ Converter = Client{}

type part struct {
	name string
	in   Input
}

func (c Client) post(ctx context.Context, path string, files []part, fields map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range files {
		w, err := mw.CreateFormFile(p.name, "file"+strings.ToLower(p.in.Suffix))
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(p.in.Data); err != nil {
			return nil, err
		}
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+path, &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("converter unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*MaxSourceBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return body, nil
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	if resp.StatusCode == http.StatusUnprocessableEntity && e.Error != "" {
		return nil, &Error{msg: e.Error}
	}
	return nil, fmt.Errorf("converter answered %d: %s", resp.StatusCode, e.Error)
}

func clipFields(clip Clip) map[string]string {
	return map[string]string{"start": num(clip.Start), "duration": num(clip.Duration)}
}

func (c Client) Sticker(ctx context.Context, src Input) ([]byte, error) {
	return c.post(ctx, "/sticker", []part{{"file", src}}, nil)
}

func (c Client) Audio(ctx context.Context, src Input, clip Clip, music bool) ([]byte, error) {
	fields := clipFields(clip)
	fields["music"] = strconv.FormatBool(music)
	return c.post(ctx, "/audio", []part{{"file", src}}, fields)
}

func (c Client) Streams(ctx context.Context, src Input) ([]string, error) {
	body, err := c.post(ctx, "/streams", []part{{"file", src}}, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Streams []string `json:"streams"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("converter: %w", err)
	}
	return out.Streams, nil
}

func (c Client) SoundSticker(ctx context.Context, visual, sound Input, clip Clip, sameSource bool) (SoundSticker, error) {
	fields := clipFields(clip)
	fields["same"] = strconv.FormatBool(sameSource)
	body, err := c.post(ctx, "/sound-sticker", []part{{"visual", visual}, {"sound", sound}}, fields)
	if err != nil {
		return SoundSticker{}, err
	}
	var out soundStickerJSON
	if err := json.Unmarshal(body, &out); err != nil {
		return SoundSticker{}, fmt.Errorf("converter: %w", err)
	}
	return SoundSticker(out), nil
}
