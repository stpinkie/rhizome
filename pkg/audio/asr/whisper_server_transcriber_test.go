package asr

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/providers"
)

func TestNewWhisperServerTranscriber(t *testing.T) {
	providers.SetModuleEndpointResolver(func(id, provideType string, autostart bool) (string, error) {
		if id == "whisper-cpp" && provideType == providers.ProvideTypeOpenAIAudio {
			return "http://127.0.0.1:18099/inference", nil
		}
		return "", nil
	})
	t.Cleanup(func() { providers.SetModuleEndpointResolver(nil) })

	mc := &config.ModelConfig{Model: "whisper", APIBase: "module://whisper-cpp"}
	tr := NewWhisperServerTranscriber(mc)
	if tr == nil {
		t.Fatal("expected transcriber for module:// api_base with openai_audio")
	}
	if tr.Name() != "whisper-server" {
		t.Fatalf("unexpected name %q", tr.Name())
	}
	if tr.endpoint != "http://127.0.0.1:18099/inference" {
		t.Fatalf("unexpected endpoint %q", tr.endpoint)
	}
}

func TestNewWhisperServerTranscriberNonModule(t *testing.T) {
	mc := &config.ModelConfig{Model: "whisper-1", APIBase: "https://api.openai.com/v1"}
	if tr := NewWhisperServerTranscriber(mc); tr != nil {
		t.Fatal("expected nil for non-module api_base")
	}
	if tr := NewWhisperServerTranscriber(nil); tr != nil {
		t.Fatal("expected nil for nil config")
	}
}

func TestWhisperServerTranscriberTranscribeData(t *testing.T) {
	var gotFile, gotFormat string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
			t.Errorf("expected multipart content type, got %q", r.Header.Get("Content-Type"))
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("multipart read: %v", err)
				break
			}
			b, _ := io.ReadAll(part)
			switch part.FormName() {
			case "file":
				gotFile = string(b)
			case "response-format":
				gotFormat = string(b)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"hello world"}`))
	}))
	defer srv.Close()

	tr := &WhisperServerTranscriber{endpoint: srv.URL, httpClient: srv.Client()}
	resp, err := tr.TranscribeData(context.Background(), []byte("fake-audio"), "clip.wav")
	if err != nil {
		t.Fatalf("TranscribeData: %v", err)
	}
	if resp.Text != "hello world" {
		t.Fatalf("unexpected text %q", resp.Text)
	}
	if gotFile != "fake-audio" {
		t.Fatalf("unexpected file payload %q", gotFile)
	}
	if gotFormat != "json" {
		t.Fatalf("unexpected response-format %q", gotFormat)
	}
}

func TestWhisperServerTranscriberHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	tr := &WhisperServerTranscriber{endpoint: srv.URL, httpClient: srv.Client()}
	if _, err := tr.TranscribeData(context.Background(), []byte("x"), "a.wav"); err == nil {
		t.Fatal("expected error on 500")
	}
}
