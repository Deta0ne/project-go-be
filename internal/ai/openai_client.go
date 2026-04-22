// Package ai contains adapters that implement domain-level AI generation
// interfaces. The package is the only one allowed to talk to external LLM
// providers; service layers depend on the domain interfaces, not on this
// package directly.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

const (
	defaultBaseURL    = "https://api.openai.com/v1"
	chatEndpoint      = "/chat/completions"
	defaultUserAgent  = "project-go-be/1.0"
	maxLoggedBodySize = 256 // bytes — keep error logs bounded and PII-free
	retryBackoff      = 400 * time.Millisecond
	maxResponseBytes  = 1 << 20 // 1 MiB cap, defensive

	// maxCompletionTokens caps the model output. A roadmap with ~6 milestones
	// and ~25 items fits comfortably under 2k output tokens; for reasoning
	// models this budget also covers the internal reasoning tokens, so we
	// give them enough headroom while still bounding worst-case latency.
	maxCompletionTokens = 4000
)

// systemPrompt is kept short on purpose: every input token is parsed by the
// model and extra words encourage longer output (= higher latency). Strict
// JSON schema already guarantees the shape, so the prompt only needs to set
// role, style and hard caps on output size.
const systemPrompt = "You are a senior project manager. Produce a delivery roadmap for the given brief. " +
	"Match the brief's language. Be concise: at most 6 milestones and 25 items total. " +
	"Keep titles under 80 chars and descriptions under 200 chars. " +
	"Parse team composition from the brief's team field and return clean list in team_members array (name + role). " +
	"Use exact names from team_members array in all suggested_assignee_label fields. " +
	"Assign realistic priorities, dependencies and roles. " +
	"Output MUST conform exactly to the supplied JSON schema."

// OpenAIClient is a thin, dependency-free wrapper around the OpenAI Chat
// Completions API. Safe for concurrent use; the *http.Client is reused across
// calls so TLS handshakes and HTTP/2 connections are amortized.
type OpenAIClient struct {
	httpClient *http.Client
	endpoint   string // pre-computed to avoid string concat on hot path
	apiKey     string
	model      string
	timeout    time.Duration

	// responseFormat is pre-built once at construction — the JSON schema is
	// immutable so rebuilding the nested map on every call would be waste.
	responseFormat responseFormat
	// reasoningEffort is computed once from the model name (empty for
	// non-reasoning models like gpt-4o so the field is omitted on the wire).
	reasoningEffort string
}

// bufferPool reuses encoding buffers across concurrent calls. Projects create
// one roadmap per POST /projects; under load the allocator sees N similarly
// sized buffers per second so pooling here is a cheap win.
var bufferPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// NewOpenAIClient builds a client with a tuned HTTP transport (HTTP/2 + pooled
// keep-alives) and pre-computes the immutable parts of every request so the
// hot path is allocation-light.
//
// timeout is enforced PER call via context.WithTimeout, not via
// http.Client.Timeout, so the parent context (e.g. the inbound HTTP request)
// can still cancel earlier if the client disconnects.
func NewOpenAIClient(apiKey, model string, timeout time.Duration) *OpenAIClient {
	if model == "" {
		model = "gpt-5-nano"
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &OpenAIClient{
		httpClient: &http.Client{
			// Explicit transport: HTTP/2 preferred, generous keep-alive pool
			// since a single busy server will hammer api.openai.com and the
			// TLS handshake is by far the most expensive non-LLM cost.
			Transport: newOpenAITransport(),
		},
		endpoint:        defaultBaseURL + chatEndpoint,
		apiKey:          apiKey,
		model:           model,
		timeout:         timeout,
		responseFormat:  buildResponseFormat(),
		reasoningEffort: reasoningEffortFor(model),
	}
}

// newOpenAITransport returns a *http.Transport tuned for a small, single-host
// connection pool. The defaults in net/http are fine for general workloads but
// short-lived connections to api.openai.com benefit from explicit HTTP/2 and
// keep-alive limits that match our expected concurrency.
func newOpenAITransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          50,
		MaxIdleConnsPerHost:   20,
		MaxConnsPerHost:       20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// reasoningEffortFor picks the fastest supported reasoning_effort value per
// model family. gpt-5 accepts "minimal" (fastest), o1/o3 cap out at "low".
// Non-reasoning models return "" so we omit the field entirely on the wire.
func reasoningEffortFor(model string) string {
	switch {
	case strings.HasPrefix(model, "gpt-5"):
		return "low"
	case strings.HasPrefix(model, "o1"), strings.HasPrefix(model, "o3"):
		return "low"
	default:
		return ""
	}
}

// Compile-time assertion that OpenAIClient satisfies the domain interface.
var _ domain.RoadmapGenerator = (*OpenAIClient)(nil)

// Wire types. Only the fields we use. Temperature is intentionally omitted:
// newer reasoning models (gpt-5-*, o1, o3) reject non-default temperature and
// return 400. Relying on each model's default keeps the client compatible
// across the catalog; json_schema strict:true already guarantees the shape.
type chatRequest struct {
	Model               string         `json:"model"`
	Messages            []chatMessage  `json:"messages"`
	ResponseFormat      responseFormat `json:"response_format"`
	MaxCompletionTokens int            `json:"max_completion_tokens,omitempty"`
	ReasoningEffort     string         `json:"reasoning_effort,omitempty"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type responseFormat struct {
	Type       string     `json:"type"`
	JSONSchema jsonSchema `json:"json_schema"`
}

type jsonSchema struct {
	Name   string         `json:"name"`
	Strict bool           `json:"strict"`
	Schema map[string]any `json:"schema"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// Generate calls the OpenAI Chat Completions API with a strict JSON schema
// matching domain.RoadmapPayload. Returns both the typed payload (for logging
// / validation) and the raw JSON bytes the provider emitted so callers can
// persist & forward the exact same byte sequence without re-marshaling.
func (c *OpenAIClient) Generate(parentCtx context.Context, brief domain.ProjectBrief) (*domain.GeneratedRoadmap, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(parentCtx, c.timeout)
	defer cancel()

	slog.Info("ai.generate start",
		"model", c.model,
		"timeout", c.timeout,
		"project_id", brief.ProjectID,
		"name_len", len(brief.Name),
		"description_len", len(brief.Description),
		"team_len", len(brief.Team),
		"estimated_duration", brief.EstimatedDuration,
	)

	body, err := c.buildChatRequest(brief)
	if err != nil {
		slog.Error("ai.generate build_request_failed",
			"project_id", brief.ProjectID,
			"err", err,
		)
		return nil, fmt.Errorf("%w: build request: %v", domain.ErrRoadmapGenerationFailed, err)
	}

	resp, err := c.doWithRetry(ctx, body)
	if err != nil {
		// Distinguish timeout from generic failure so handlers can map to 504 vs 502.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			slog.Warn("ai.generate timeout",
				"project_id", brief.ProjectID,
				"elapsed", time.Since(start).Round(time.Millisecond),
				"timeout", c.timeout,
				"err", redactErr(err),
			)
			return nil, fmt.Errorf("%w: %v", domain.ErrRoadmapGenerationTimeout, redactErr(err))
		}
		slog.Error("ai.generate http_failed",
			"project_id", brief.ProjectID,
			"elapsed", time.Since(start).Round(time.Millisecond),
			"err", redactErr(err),
		)
		return nil, fmt.Errorf("%w: %v", domain.ErrRoadmapGenerationFailed, redactErr(err))
	}

	result, err := parseChatResponse(resp)
	if err != nil {
		slog.Error("ai.generate parse_failed",
			"project_id", brief.ProjectID,
			"elapsed", time.Since(start).Round(time.Millisecond),
			"response_preview", truncate(resp, maxLoggedBodySize),
			"err", err,
		)
		return nil, fmt.Errorf("%w: %v", domain.ErrRoadmapGenerationFailed, err)
	}

	slog.Info("ai.generate ok",
		"project_id", brief.ProjectID,
		"model", result.Model,
		"elapsed", time.Since(start).Round(time.Millisecond),
		"summary_len", len(result.Payload.Summary),
		"milestones", len(result.Payload.Milestones),
		"items", len(result.Payload.Items),
		"raw_bytes", len(result.RawPayload),
	)
	return result, nil
}

// doWithRetry performs the HTTP round-trip and retries once on 429 or 5xx
// inside the call's deadline budget. Any non-retryable failure returns
// immediately. The returned bytes are the raw response body (always read fully
// so connections can be returned to the pool).
func (c *OpenAIClient) doWithRetry(ctx context.Context, body []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			slog.Warn("ai.http retry",
				"endpoint", c.endpoint,
				"attempt", attempt+1,
				"backoff", retryBackoff,
				"prev_err", redactErr(lastErr),
			)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(retryBackoff):
			}
		}

		callStart := time.Now()
		respBody, status, err := c.do(ctx, body)
		latency := time.Since(callStart).Round(time.Millisecond)
		if err != nil {
			lastErr = err
			slog.Warn("ai.http transport_error",
				"endpoint", c.endpoint,
				"attempt", attempt+1,
				"latency", latency,
				"err", redactErr(err),
			)
			// transport-level error (timeout, DNS, TLS) — retry once.
			continue
		}
		if status >= 200 && status < 300 {
			slog.Debug("ai.http ok",
				"endpoint", c.endpoint,
				"status", status,
				"attempt", attempt+1,
				"latency", latency,
				"resp_bytes", len(respBody),
			)
			return respBody, nil
		}
		// 4xx other than 429 are not retryable — failing immediately preserves
		// the actual cause (auth, schema, invalid model, etc.).
		if status != http.StatusTooManyRequests && status < 500 {
			slog.Error("ai.http non_retryable",
				"endpoint", c.endpoint,
				"status", status,
				"attempt", attempt+1,
				"latency", latency,
				"body_preview", truncate(respBody, maxLoggedBodySize),
			)
			return nil, fmt.Errorf("openai status %d: %s", status, truncate(respBody, maxLoggedBodySize))
		}
		slog.Warn("ai.http retryable",
			"endpoint", c.endpoint,
			"status", status,
			"attempt", attempt+1,
			"latency", latency,
			"body_preview", truncate(respBody, maxLoggedBodySize),
		)
		lastErr = fmt.Errorf("openai status %d: %s", status, truncate(respBody, maxLoggedBodySize))
	}
	return nil, lastErr
}

func (c *OpenAIClient) do(ctx context.Context, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	// Drain the body into a pooled buffer then copy out — the returned slice
	// outlives the buffer so we can't return the buffer's bytes directly
	// without risking reuse-after-return data races.
	buf := bufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufferPool.Put(buf)

	if _, err := io.Copy(buf, io.LimitReader(resp.Body, maxResponseBytes)); err != nil {
		return nil, resp.StatusCode, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, resp.StatusCode, nil
}

func (c *OpenAIClient) buildChatRequest(brief domain.ProjectBrief) ([]byte, error) {
	briefJSON, err := json.Marshal(brief)
	if err != nil {
		return nil, fmt.Errorf("marshal brief: %w", err)
	}

	req := chatRequest{
		Model: c.model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: "Project brief (JSON):\n" + string(briefJSON)},
		},
		ResponseFormat:      c.responseFormat,
		MaxCompletionTokens: maxCompletionTokens,
		ReasoningEffort:     c.reasoningEffort,
	}
	return json.Marshal(req)
}

// buildResponseFormat builds the immutable json_schema envelope once. strict:
// true requires every property to be listed in "required" and forbids
// additionalProperties on every object, so the model cannot drift.
func buildResponseFormat() responseFormat {
	return responseFormat{
		Type: "json_schema",
		JSONSchema: jsonSchema{
			Name:   "project_roadmap",
			Strict: true,
			Schema: roadmapJSONSchema(),
		},
	}
}

// roadmapJSONSchema mirrors domain.RoadmapPayload exactly. Built once at
// construction time (see buildResponseFormat) — the returned map is shared by
// every outgoing request, which is safe because neither we nor encoding/json
// mutates it after construction.
func roadmapJSONSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"summary", "team_members", "milestones", "items"},
		"properties": map[string]any{
			"summary": map[string]any{"type": "string"},
			"team_members": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"name", "role"},
					"properties": map[string]any{
						"name": map[string]any{"type": "string"},
						"role": map[string]any{"type": "string"},
					},
				},
			},
			"milestones": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"title", "description", "estimated_duration"},
					"properties": map[string]any{
						"title":              map[string]any{"type": "string"},
						"description":        map[string]any{"type": "string"},
						"estimated_duration": map[string]any{"type": "string"},
					},
				},
			},
			"items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required": []string{
						"title", "description", "priority", "estimated_days",
						"milestone_index", "depends_on", "suggested_role",
						"suggested_assignee_label",
					},
					"properties": map[string]any{
						"title":       map[string]any{"type": "string"},
						"description": map[string]any{"type": "string"},
						"priority": map[string]any{
							"type": "string",
							"enum": []string{"low", "medium", "high"},
						},
						"estimated_days":  map[string]any{"type": "integer", "minimum": 0},
						"milestone_index": map[string]any{"type": "integer", "minimum": 0},
						"depends_on": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "string"},
						},
						"suggested_role":           map[string]any{"type": "string"},
						"suggested_assignee_label": map[string]any{"type": "string"},
					},
				},
			},
		},
	}
}

func parseChatResponse(raw []byte) (*domain.GeneratedRoadmap, error) {
	var resp chatResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode chat response: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("openai error %s: %s", resp.Error.Type, resp.Error.Message)
	}
	if len(resp.Choices) == 0 {
		return nil, errors.New("openai response had no choices")
	}
	content := resp.Choices[0].Message.Content
	if content == "" {
		return nil, errors.New("openai response choice was empty")
	}
	var payload domain.RoadmapPayload
	// strict JSON schema guarantees a valid RoadmapPayload; this Unmarshal is
	// essentially a structural assertion plus type conversion, so it's cheap.
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		return nil, fmt.Errorf("decode roadmap payload: %w", err)
	}
	// Take an owned copy of the raw content so callers can persist/forward it
	// without holding on to the parent response buffer.
	raw = append([]byte(nil), content...)
	return &domain.GeneratedRoadmap{
		Payload:    &payload,
		RawPayload: raw,
		Model:      resp.Model,
	}, nil
}

// truncate returns the first n bytes of b as a string. Used to bound how much
// upstream response data ends up in our error chains/logs.
func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "...(truncated)"
}

// redactErr scrubs anything resembling a Bearer token from an error string so
// API keys never leak into logs even if the upstream echoes the auth header.
func redactErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	const marker = "Bearer "
	for {
		i := strings.Index(s, marker)
		if i == -1 {
			return s
		}
		end := i + len(marker)
		j := end
		for j < len(s) && s[j] != ' ' && s[j] != '"' && s[j] != '\n' {
			j++
		}
		s = s[:end] + "[redacted]" + s[j:]
	}
}
