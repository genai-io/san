package llm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	defaultGeminiBaseURL   = "https://generativelanguage.googleapis.com"
	vertexCloudScope       = "https://www.googleapis.com/auth/cloud-platform"
	audioTranscribeTimeout = 20 * time.Second
)

const geminiAudioTranscribePrompt = `Transcribe the user's speech accurately.
Preserve programming identifiers, CLI commands, file paths, and mixed Chinese/English technical terms verbatim.
Output ONLY the transcript text with no markdown, timestamps, or commentary.
If the audio contains only silence or background noise with no intelligible speech, output nothing.`

// AudioTarget identifies the resolved audio-capable fast model endpoint.
type AudioTarget struct {
	Provider string
	ModelID  string
	API      ai.API
	BaseURL  string
	DataURI  bool
}

// AudioTranscription holds one completed audio-to-text transcription.
type AudioTranscription struct {
	Text    string
	Target  AudioTarget
	Elapsed time.Duration
}

var (
	audioHTTPClient  = &http.Client{Timeout: audioTranscribeTimeout}
	vertexTokenFunc  = defaultVertexAccessToken
	hasVertexADCFunc = HasVertexADC

	vertexTSMu  sync.Mutex
	vertexTS    oauth2.TokenSource
	vertexTSKey string
)

func vertexADCCacheKey() string {
	meta := strings.TrimSpace(os.Getenv("GCE_METADATA_HOST"))
	p := vertexADCPath()
	if p == "" {
		return meta
	}
	fi, err := os.Stat(p)
	if err != nil {
		return fmt.Sprintf("%s\x00%s\x00missing", meta, p)
	}
	return fmt.Sprintf("%s\x00%s\x00%d\x00%d", meta, p, fi.Size(), fi.ModTime().UnixNano())
}

func cachedVertexTokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	key := vertexADCCacheKey()
	vertexTSMu.Lock()
	if vertexTS != nil && vertexTSKey == key {
		ts := vertexTS
		vertexTSMu.Unlock()
		return ts, nil
	}
	vertexTSMu.Unlock()

	ts, err := google.DefaultTokenSource(ctx, vertexCloudScope)
	if err != nil {
		return nil, fmt.Errorf("vertex ADC token source: %w", err)
	}
	vertexTSMu.Lock()
	vertexTS = ts
	vertexTSKey = key
	vertexTSMu.Unlock()
	return ts, nil
}

func defaultVertexAccessToken(ctx context.Context) (string, error) {
	tokCtx, cancel := context.WithTimeout(ctx, audioTranscribeTimeout)
	defer cancel()

	type tokenResult struct {
		tok string
		err error
	}
	ch := make(chan tokenResult, 1)
	go func() {
		ts, err := cachedVertexTokenSource(tokCtx)
		if err != nil {
			ch <- tokenResult{err: err}
			return
		}
		tok, err := ts.Token()
		if err != nil {
			ch <- tokenResult{err: fmt.Errorf("vertex ADC token: %w", err)}
			return
		}
		if strings.TrimSpace(tok.AccessToken) == "" {
			ch <- tokenResult{err: errors.New("vertex ADC returned empty access token")}
			return
		}
		ch <- tokenResult{tok: tok.AccessToken}
	}()

	select {
	case res := <-ch:
		return res.tok, res.err
	case <-tokCtx.Done():
		return "", fmt.Errorf("vertex ADC token: %w", tokCtx.Err())
	}
}

// SupportsAudio reports whether a resolved Fast model supports native audio
// input with active credentials.
func SupportsAudio(target ResolvedModel) bool {
	_, err := ResolveAudioTarget(target)
	return err == nil
}

// ResolveAudioTarget resolves audio transcription strictly from an already-resolved
// Fast model target (honoring its resolved ProviderID and AuthMethod).
func ResolveAudioTarget(target ResolvedModel) (AudioTarget, error) {
	modelID := strings.TrimSpace(target.ModelID)
	if modelID == "" {
		return AudioTarget{}, errors.New("Fast model (System 1) is not configured in /models → Auto")
	}
	pid, auth := NormalizeProviderAuth(target.ProviderID, target.AuthMethod)
	if pid == "" && target.Provider != nil {
		pid, auth = ParseProviderKey(target.Provider.Name())
		pid, auth = NormalizeProviderAuth(pid, auth)
	}
	displayRef := modelID
	if pid != "" {
		displayRef = providerKey(pid, auth) + "/" + modelID
	}
	switch pid {
	case Google:
		return resolveGoogleAudioTarget(auth, modelID, displayRef)
	case Alibaba:
		return resolveAlibabaAudioTarget(auth, modelID, displayRef)
	case OpenAI:
		return resolveOpenAIAudioTarget(auth, modelID, displayRef)
	case CustomProvider:
		return resolveCustomAudioTarget(auth, modelID, displayRef)
	default:
		return AudioTarget{}, fmt.Errorf("Fast model %q is text-only; choose an audio-capable model (e.g. Gemini or Qwen-Omni) in /models → Auto for voice", displayRef)
	}
}

func resolveGoogleAudioTarget(auth AuthMethod, modelID, displayRef string) (AudioTarget, error) {
	checkAPIKey := func() (AudioTarget, error) {
		if !isAudioCapableGeminiModel("google", modelID) {
			return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", displayRef)
		}
		if cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY")) == "" {
			return AudioTarget{}, errors.New("GOOGLE_API_KEY (or GEMINI_API_KEY) is not set for Gemini voice input")
		}
		return AudioTarget{
			Provider: providerKey(Google, AuthAPIKey),
			ModelID:  modelID,
			API:      ai.APIGoogleGenAI,
		}, nil
	}
	checkVertex := func() (AudioTarget, error) {
		if !isAudioCapableGeminiModel("google-vertex", modelID) {
			return AudioTarget{}, fmt.Errorf("Fast model %q does not support audio input", displayRef)
		}
		if resolveVertexImageProject() == "" {
			return AudioTarget{}, errors.New("GOOGLE_CLOUD_PROJECT is not set for Vertex Gemini voice input")
		}
		if !hasVertexADCFunc() {
			return AudioTarget{}, errors.New("Google ADC credentials not found; run `gcloud auth application-default login` for Vertex voice input")
		}
		return AudioTarget{
			Provider: providerKey(Google, AuthVertex),
			ModelID:  modelID,
			API:      ai.APIGoogleVertex,
		}, nil
	}

	switch auth {
	case AuthVertex:
		return checkVertex()
	case AuthAPIKey:
		return checkAPIKey()
	case "":
		if target, err := checkAPIKey(); err == nil {
			return target, nil
		}
		if target, err := checkVertex(); err == nil {
			return target, nil
		}
		return checkAPIKey()
	default:
		return AudioTarget{}, fmt.Errorf("Fast model %q uses unsupported auth %q for voice input", displayRef, auth)
	}
}

// SupportsFastVoice reports whether the currently configured Fast model
// (System 1, models.fast) supports native audio input with active credentials.
func SupportsFastVoice(cfg *setting.Data) bool {
	_, err := ResolveFastAudioTarget(cfg)
	return err == nil
}

// ResolveFastAudioTarget resolves audio transcription strictly from the
// configured models.fast (Fast model / System 1) slot. Non-audio fast models
// (e.g. text-only Claude/DeepSeek) stay text-only and never silently fall back
// to another provider.
func ResolveFastAudioTarget(cfg *setting.Data) (AudioTarget, error) {
	if cfg == nil {
		return AudioTarget{}, errors.New("Fast model (System 1) is not configured")
	}
	slot := cfg.ResolveModelConfig(setting.SlotFast)
	if slot.IsZero() || slot.IsInherit() || setting.IsAutoModel(slot.Model) {
		return AudioTarget{}, errors.New("Fast model (System 1) is not configured in /models → Auto")
	}

	provPart, modelID, ok := strings.Cut(strings.TrimSpace(slot.Model), "/")
	if !ok || strings.TrimSpace(modelID) == "" {
		return AudioTarget{}, fmt.Errorf("Fast model %q does not support voice input; choose an audio-capable model (e.g. Gemini or Qwen-Omni) in /models → Auto", slot.Model)
	}
	provPart = strings.ToLower(strings.TrimSpace(provPart))
	modelID = strings.TrimSpace(modelID)

	switch provPart {
	case "google":
		return resolveGoogleAudioTarget("", modelID, slot.Model)
	case "google:api_key":
		return resolveGoogleAudioTarget(AuthAPIKey, modelID, slot.Model)
	case "google:vertex", "vertex":
		return resolveGoogleAudioTarget(AuthVertex, modelID, slot.Model)
	case "alibaba":
		return resolveAlibabaAudioTarget("", modelID, slot.Model)
	case "alibaba:api_key":
		return resolveAlibabaAudioTarget(AuthAPIKey, modelID, slot.Model)
	case "openai":
		return resolveOpenAIAudioTarget("", modelID, slot.Model)
	case "openai:api_key":
		return resolveOpenAIAudioTarget(AuthAPIKey, modelID, slot.Model)
	case "custom":
		return resolveCustomAudioTarget("", modelID, slot.Model)
	case "custom:api_key":
		return resolveCustomAudioTarget(AuthAPIKey, modelID, slot.Model)
	default:
		return AudioTarget{}, fmt.Errorf("Fast model %q is text-only; choose an audio-capable model (e.g. Gemini or Qwen-Omni) in /models → Auto for voice", slot.Model)
	}
}

func isAudioCapableGeminiModel(vendorID, modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if !strings.HasPrefix(lower, "gemini") {
		return false
	}
	if strings.Contains(lower, "image") || strings.Contains(lower, "embedding") || strings.Contains(lower, "tts") || strings.Contains(lower, "computer-use") {
		return false
	}
	if l, ok := loadedModelData()[vendorID]; ok {
		if spec, found := l.find(modelID); found && spec.Modalities != nil && len(spec.Modalities.Input) > 0 {
			return slices.Contains(spec.Modalities.Input, "audio")
		}
	}
	return true
}

func geminiVendorIDForAPI(api ai.API) string {
	if api == ai.APIGoogleVertex {
		return "google-vertex"
	}
	return "google"
}

// TranscribeAudio sends raw audio bytes (e.g. audio/wav) to the audio-capable
// models.fast endpoint and returns the verbatim transcript.
func TranscribeAudio(ctx context.Context, cfg *setting.Data, audio []byte, mimeType string) (AudioTranscription, error) {
	target, err := ResolveFastAudioTarget(cfg)
	if err != nil {
		return AudioTranscription{}, err
	}
	return TranscribeAudioWithTarget(ctx, target, audio, mimeType)
}

// TranscribeAudioWithTarget sends raw audio bytes to an already-resolved audio
// endpoint and returns the verbatim transcript.
func TranscribeAudioWithTarget(ctx context.Context, target AudioTarget, audio []byte, mimeType string) (AudioTranscription, error) {
	res, err := CompleteAudioPromptWithTarget(ctx, target, geminiAudioTranscribePrompt, "Transcribe this audio.", audio, mimeType, 512)
	if err != nil {
		return AudioTranscription{}, err
	}
	res.Text = CleanTranscript(res.Text)
	return res, nil
}

// CompleteAudioPrompt resolves models.fast and sends raw audio bytes alongside
// a custom system prompt and user context in one multimodal round-trip.
func CompleteAudioPrompt(ctx context.Context, cfg *setting.Data, systemPrompt, userPrompt string, audio []byte, mimeType string, maxOutputTokens int, admission ...CompletionAdmission) (AudioTranscription, error) {
	target, err := ResolveFastAudioTarget(cfg)
	if err != nil {
		return AudioTranscription{}, err
	}
	return CompleteAudioPromptWithTarget(ctx, target, systemPrompt, userPrompt, audio, mimeType, maxOutputTokens, admission...)
}

// CompleteAudioPromptWithTarget sends raw audio bytes to an already-resolved
// audio endpoint alongside a custom system prompt and user context in one
// multimodal round-trip. Optional CompletionAdmission records the request and
// token usage into the owning session for Inspector visibility.
func CompleteAudioPromptWithTarget(ctx context.Context, target AudioTarget, systemPrompt, userPrompt string, audio []byte, mimeType string, maxOutputTokens int, admission ...CompletionAdmission) (AudioTranscription, error) {
	if len(audio) == 0 {
		return AudioTranscription{}, errors.New("empty audio payload")
	}
	mimeType = strings.TrimSpace(mimeType)
	if mimeType == "" {
		mimeType = "audio/wav"
	}
	if maxOutputTokens <= 0 {
		maxOutputTokens = 512
	}

	var admit CompletionAdmission
	for _, fn := range admission {
		if fn != nil {
			admit = fn
			break
		}
	}
	var finish CompletionFinish
	if admit != nil {
		reqModel := ai.Model{ID: target.ModelID, API: target.API}
		reqPayload := &ai.Request{
			System:    systemPrompt,
			Messages:  []ai.Message{ai.UserMessage(strings.TrimSpace(userPrompt) + fmt.Sprintf("\n[%s · %d bytes]", mimeType, len(audio)))},
			MaxTokens: maxOutputTokens,
		}
		f, aerr := admit(ctx, target.Provider, reqModel, reqPayload)
		if aerr != nil {
			return AudioTranscription{}, aerr
		}
		finish = f
	}
	recordOutcome := func(text string, usage ai.Usage, callErr error) {
		if finish == nil {
			return
		}
		var aiResp *ai.Response
		if callErr == nil {
			aiResp = &ai.Response{
				Content:    []ai.Block{ai.TextBlock(text)},
				Usage:      usage,
				StopReason: ai.StopEndTurn,
			}
		}
		_ = finish(ctx, aiResp, callErr)
	}

	start := time.Now()
	if target.API == ai.APIOpenAIChat {
		text, usage, err := completeOpenAIAudio(ctx, target, systemPrompt, userPrompt, audio, mimeType, maxOutputTokens)
		if err != nil {
			recordOutcome("", usage, err)
			return AudioTranscription{}, err
		}
		trimmed := strings.TrimSpace(text)
		recordOutcome(trimmed, usage, nil)
		return AudioTranscription{
			Text:    trimmed,
			Target:  target,
			Elapsed: time.Since(start),
		}, nil
	}

	endpointURL, headers, err := buildGeminiAudioEndpoint(ctx, target)
	if err != nil {
		recordOutcome("", ai.Usage{}, err)
		return AudioTranscription{}, err
	}

	reqBody := buildGeminiAudioRequestBody(geminiVendorIDForAPI(target.API), target.ModelID, systemPrompt, userPrompt, audio, mimeType, maxOutputTokens)
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		err = fmt.Errorf("marshal audio request: %w", err)
		recordOutcome("", ai.Usage{}, err)
		return AudioTranscription{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(rawReq))
	if err != nil {
		err = fmt.Errorf("build audio request: %w", err)
		recordOutcome("", ai.Usage{}, err)
		return AudioTranscription{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := audioHTTPClient.Do(httpReq)
	if err != nil {
		err = fmt.Errorf("gemini audio request failed: %w", err)
		recordOutcome("", ai.Usage{}, err)
		return AudioTranscription{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		err = fmt.Errorf("read gemini audio response: %w", err)
		recordOutcome("", ai.Usage{}, err)
		return AudioTranscription{}, err
	}
	if resp.StatusCode >= 400 {
		err = fmt.Errorf("gemini audio request failed (%d): %s", resp.StatusCode, parseGeminiErrorMessage(body))
		recordOutcome("", ai.Usage{}, err)
		return AudioTranscription{}, err
	}

	text, usage, err := parseGeminiAudioResponse(body)
	if err != nil {
		recordOutcome("", usage, err)
		return AudioTranscription{}, err
	}
	trimmed := strings.TrimSpace(text)
	recordOutcome(trimmed, usage, nil)
	return AudioTranscription{
		Text:    trimmed,
		Target:  target,
		Elapsed: time.Since(start),
	}, nil
}

func buildGeminiAudioEndpoint(ctx context.Context, target AudioTarget) (string, map[string]string, error) {
	escapedModel := url.PathEscape(target.ModelID)
	switch target.API {
	case ai.APIGoogleGenAI:
		key := cmp.Or(secret.Resolve("GOOGLE_API_KEY"), secret.Resolve("GEMINI_API_KEY"))
		if key == "" {
			return "", nil, errors.New("GOOGLE_API_KEY is not set")
		}
		base := strings.TrimRight(cmp.Or(secret.Resolve("GOOGLE_BASE_URL"), secret.Resolve("GEMINI_BASE_URL"), defaultGeminiBaseURL), "/")
		base = strings.TrimSuffix(base, "/v1beta")
		endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", base, escapedModel)
		return endpoint, map[string]string{"x-goog-api-key": key}, nil

	case ai.APIGoogleVertex:
		project := resolveVertexImageProject()
		if project == "" {
			return "", nil, errors.New("GOOGLE_CLOUD_PROJECT is not set")
		}
		region := strings.TrimSpace(resolveVertexImageRegion())
		host := "https://aiplatform.googleapis.com"
		if region == "" || strings.EqualFold(region, "global") {
			region = "global"
		} else {
			host = fmt.Sprintf("https://%s-aiplatform.googleapis.com", region)
		}
		tok, err := vertexTokenFunc(ctx)
		if err != nil {
			return "", nil, err
		}
		endpoint := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			host, url.PathEscape(project), url.PathEscape(region), escapedModel)
		return endpoint, map[string]string{"Authorization": "Bearer " + tok}, nil

	default:
		return "", nil, fmt.Errorf("unsupported audio API %q", target.API)
	}
}

func buildGeminiAudioRequestBody(vendorID, modelID, systemPrompt, userPrompt string, audio []byte, mimeType string, maxOutputTokens int) map[string]any {
	if maxOutputTokens <= 0 {
		maxOutputTokens = 512
	}
	genCfg := map[string]any{
		"temperature":     0,
		"maxOutputTokens": maxOutputTokens,
	}

	canDisableThinking := false
	supportsMinimalLevel := false
	inCatalog := false
	if l, ok := loadedModelData()[vendorID]; ok {
		if spec, found := l.find(modelID); found {
			inCatalog = true
			for _, opt := range spec.ReasoningOptions {
				switch strings.ToLower(strings.TrimSpace(opt.Type)) {
				case "toggle":
					canDisableThinking = true
				case "level", "effort":
					if slices.ContainsFunc(opt.Values, func(v string) bool { return strings.EqualFold(v, "minimal") }) {
						supportsMinimalLevel = true
					}
				}
			}
		}
	}
	lower := strings.ToLower(modelID)
	if !inCatalog && strings.Contains(lower, "2.5-flash") {
		canDisableThinking = true
	}

	switch {
	case canDisableThinking:
		genCfg["thinkingConfig"] = map[string]any{"thinkingBudget": 0}
	case supportsMinimalLevel:
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": "minimal"}
		genCfg["maxOutputTokens"] = max(maxOutputTokens, 1024)
	case strings.Contains(lower, "2.5-pro") || strings.Contains(lower, "gemini-3"):
		genCfg["maxOutputTokens"] = max(maxOutputTokens, 2048)
	}

	if strings.TrimSpace(userPrompt) == "" {
		userPrompt = "Transcribe this audio."
	}
	return map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": systemPrompt}},
		},
		"contents": []map[string]any{
			{
				"role": "user",
				"parts": []map[string]any{
					{
						"inlineData": map[string]any{
							"mimeType": mimeType,
							"data":     base64.StdEncoding.EncodeToString(audio),
						},
					},
					{"text": userPrompt},
				},
			},
		},
		"generationConfig": genCfg,
	}
}

func parseGeminiAudioResponse(body []byte) (string, ai.Usage, error) {
	var parsed struct {
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", ai.Usage{}, fmt.Errorf("parse gemini audio response: %w", err)
	}
	usage := ai.Usage{
		Input:  parsed.UsageMetadata.PromptTokenCount,
		Output: parsed.UsageMetadata.CandidatesTokenCount,
	}
	if reason := strings.TrimSpace(parsed.PromptFeedback.BlockReason); reason != "" {
		return "", usage, fmt.Errorf("gemini audio request blocked (%s)", reason)
	}
	if len(parsed.Candidates) == 0 {
		return "", usage, nil
	}
	cand := parsed.Candidates[0]
	var sb strings.Builder
	for _, p := range cand.Content.Parts {
		if p.Thought || p.Text == "" {
			continue
		}
		sb.WriteString(p.Text)
	}
	if sb.Len() == 0 {
		switch strings.ToUpper(strings.TrimSpace(cand.FinishReason)) {
		case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "MAX_TOKENS":
			return "", usage, fmt.Errorf("gemini audio transcription stopped (%s)", cand.FinishReason)
		}
	}
	return sb.String(), usage, nil
}

func parseGeminiErrorMessage(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return strings.TrimSpace(parsed.Error.Message)
	}
	msg := strings.TrimSpace(string(body))
	if runes := []rune(msg); len(runes) > 200 {
		msg = string(runes[:200]) + "…"
	}
	return msg
}

// CleanTranscript trims whitespace and normalizes silence/noise markers to "".
func CleanTranscript(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "", `""`, `''`, "[silence]", "(silence)", "[no speech]", "(no speech)", "[inaudible]", "(inaudible)", "silence":
		return ""
	}
	return s
}
