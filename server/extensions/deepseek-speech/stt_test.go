package deepseekspeech

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEncodeWAV(t *testing.T) {
	pcm := make([]byte, 321) // odd length to verify even truncation
	for i := 0; i < 320; i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:i+2], uint16(i))
	}
	wav := encodeWAV(pcm)
	if len(wav) != 44+320 {
		t.Fatalf("wav len=%d, want %d", len(wav), 44+320)
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[12:16]) != "fmt " || string(wav[36:40]) != "data" {
		t.Fatalf("invalid WAV header markers: %q", wav[:44])
	}
	if got := binary.LittleEndian.Uint32(wav[24:28]); got != sampleRate {
		t.Fatalf("sample rate=%d, want %d", got, sampleRate)
	}
	if got := binary.LittleEndian.Uint32(wav[40:44]); got != 320 {
		t.Fatalf("data size=%d, want 320", got)
	}
}

func TestTranscribeWAVMultipartAndResponse(t *testing.T) {
	var (
		gotAuth     string
		gotFields   map[string][]string
		gotFilename string
		gotWAVHead  []byte
	)
	const key = "sk-deepseek-test-key-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotFields = r.MultipartForm.Value
		file, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("FormFile: %v", err)
			return
		}
		defer file.Close()
		gotFilename = hdr.Filename
		data, _ := io.ReadAll(file)
		if len(data) >= 12 {
			gotWAVHead = data[:12]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id":  "req-1",
			"text":        " Hello DeepSeek. ",
			"duration_ms": 1500,
		})
	}))
	defer srv.Close()

	pcm := make([]byte, 2*bytesPerSec) // 2 seconds
	res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, key, pcm, 10.0)
	if err != nil {
		t.Fatalf("transcribeWAV: %v", err)
	}
	if gotAuth != "Bearer "+key {
		t.Fatalf("Authorization=%q, want Bearer key", gotAuth)
	}
	if len(gotFields) != 0 {
		t.Fatalf("unexpected extra multipart fields: %v", gotFields)
	}
	if gotFilename != "audio.wav" || !bytes.Equal(gotWAVHead[:4], []byte("RIFF")) || !bytes.Equal(gotWAVHead[8:12], []byte("WAVE")) {
		t.Fatalf("unexpected file upload: name=%q head=%q", gotFilename, gotWAVHead)
	}
	if len(res.sentences) != 1 {
		t.Fatalf("sentences=%+v, want 1", res.sentences)
	}
	if res.sentences[0].start != 10.0 || res.sentences[0].end != 12.0 || res.sentences[0].text != "Hello DeepSeek." {
		t.Fatalf("sentence[0] = %+v", res.sentences[0])
	}
	if res.duration != 1.5 {
		t.Fatalf("duration=%v, want 1.5", res.duration)
	}
}

func TestTranscribeWAVFallbacksAndErrors(t *testing.T) {
	t.Run("empty text yields no sentences and the chunk duration", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"request_id":"r","text":"","duration_ms":0}`))
		}))
		defer srv.Close()
		res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "k", make([]byte, bytesPerSec), 5.0)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.sentences) != 0 || res.duration != 1.0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("http status errors map to failure kinds without the key", func(t *testing.T) {
		const key = "sk-secret-do-not-leak"
		for _, tc := range []struct {
			status   int
			body     string
			wantKind string
		}{
			{http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`, failForbidden},
			{http.StatusForbidden, `{"error":"forbidden"}`, failForbidden},
			{http.StatusNotFound, `{"detail":"not found"}`, failNotFound},
			{http.StatusTooManyRequests, `{"error":{"message":"rate limit"}}`, failBusy},
			{http.StatusInternalServerError, `internal error`, failFailed},
			{http.StatusServiceUnavailable, `overloaded`, failBusy},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, key, pcm, 0)
			srv.Close()
			if err == nil || kindOf(err) != tc.wantKind {
				t.Errorf("status %d: err=%v (kind=%s), want %s", tc.status, err, kindOf(err), tc.wantKind)
			}
			if err != nil && strings.Contains(err.Error(), key) {
				t.Errorf("status %d: error leaked the key: %v", tc.status, err)
			}
		}
	})

	t.Run("audio over 120 seconds is refused before the network", func(t *testing.T) {
		tooLong := make([]byte, (maxASRSeconds+1)*bytesPerSec)
		_, err := transcribeWAV(t.Context(), &http.Client{}, "http://127.0.0.1:1", "k", tooLong, 0)
		if err == nil || kindOf(err) != failFailed {
			t.Fatalf("expected failure for long audio, got %v", err)
		}
	})
}
