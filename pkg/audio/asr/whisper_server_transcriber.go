package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/providers"
)

// WhisperServerTranscriber transcribes audio through a whisper.cpp
// whisper-server module (catalog provides type "openai_audio"). The
// endpoint resolved from module://<id> already includes the server's
// transcription path (e.g. http://127.0.0.1:8080/inference), so this client
// posts the OpenAI-style multipart body directly to it.
type WhisperServerTranscriber struct {
	endpoint   string
	modelID    string
	httpClient *http.Client
}

// NewWhisperServerTranscriber returns a transcriber bound to a whisper.cpp
// server endpoint, or nil when the model config does not resolve an
// openai_audio provider (e.g. daemonless use, or the module does not
// provide audio).
func NewWhisperServerTranscriber(modelCfg *config.ModelConfig) *WhisperServerTranscriber {
	if modelCfg == nil || !providers.IsModuleAPIBase(modelCfg.APIBase) {
		return nil
	}
	endpoint, err := providers.ResolveProvideAPIBase(modelCfg, providers.ProvideTypeOpenAIAudio)
	if err != nil || strings.TrimSpace(endpoint) == "" {
		return nil
	}
	_, modelID := providers.ExtractProtocol(modelCfg)
	if modelID == "" {
		modelID = strings.TrimSpace(modelCfg.Model)
	}
	return &WhisperServerTranscriber{
		endpoint: strings.TrimRight(endpoint, "/"),
		modelID:  modelID,
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
	}
}

func (t *WhisperServerTranscriber) Name() string {
	return "whisper-server"
}

// Transcribe posts the audio file to the server's /inference-style endpoint
// as multipart form data and parses the {"text": ...} response.
func (t *WhisperServerTranscriber) Transcribe(
	ctx context.Context,
	audioFilePath string,
) (*TranscriptionResponse, error) {
	data, err := os.ReadFile(audioFilePath) //nolint:gosec // path comes from the media store
	if err != nil {
		return nil, fmt.Errorf("failed to read audio file: %w", err)
	}
	return t.TranscribeData(ctx, data, filepath.Base(audioFilePath))
}

// TranscribeData is the in-memory variant used by callers that already hold
// the audio bytes.
func (t *WhisperServerTranscriber) TranscribeData(
	ctx context.Context,
	data []byte,
	filename string,
) (*TranscriptionResponse, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty audio payload")
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, fmt.Errorf("failed to create form file: %w", err)
	}
	if _, err := part.Write(data); err != nil {
		return nil, fmt.Errorf("failed to write audio data: %w", err)
	}
	_ = writer.WriteField("response-format", "json")
	_ = writer.WriteField("temperature", "0")
	if t.modelID != "" {
		_ = writer.WriteField("model", t.modelID)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, &body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("whisper-server request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("whisper-server returned %d: %s", resp.StatusCode, truncateBody(respBody))
	}

	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse whisper-server response: %w", err)
	}
	return &TranscriptionResponse{Text: strings.TrimSpace(parsed.Text)}, nil
}

func truncateBody(b []byte) string {
	s := string(b)
	if len(s) > 256 {
		return s[:256] + "…"
	}
	return s
}
