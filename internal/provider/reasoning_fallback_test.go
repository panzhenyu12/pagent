package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

type reasoningTransport func(*http.Request) (*http.Response, error)

func (f reasoningTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNonStreamingReasoningFallback(t *testing.T) {
	for _, tc := range []struct {
		code     int
		param    string
		attempts int
	}{{400, "reasoning", 2}, {422, "reasoning.effort", 2}, {400, "temperature", 1}, {500, "reasoning", 1}} {
		attempts := 0
		transport := reasoningTransport(func(req *http.Request) (*http.Response, error) {
			attempts++
			var body map[string]json.RawMessage
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if attempts == 1 && !strings.Contains(string(body["reasoning"]), "high") || attempts > 1 && body["reasoning"] != nil {
				t.Fatalf("unexpected reasoning: %s", body["reasoning"])
			}
			status := tc.code
			raw := `{"error":{"type":"invalid_request_error","message":"Unsupported parameter","param":"` + tc.param + `","code":"unsupported_parameter"}}`
			if attempts > 1 {
				status = 200
				raw = `{"id":"resp_a","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw)), Request: req}, nil
		})
		client := openai.NewClient(option.WithHTTPClient(&http.Client{Transport: transport}), option.WithBaseURL("https://gateway.invalid/v1"), option.WithAPIKey("fixture"), option.WithMaxRetries(0))
		p := &OpenAIResponsesProvider{client: client, model: "fixture"}
		resp, err := p.Complete(t.Context(), TurnRequest{ThinkingLevel: ThinkingHigh, Messages: []Message{NewUserMessage("test")}})
		if attempts != tc.attempts || tc.attempts == 2 && (err != nil || resp.Text != "ok") || tc.attempts == 1 && err == nil {
			t.Fatalf("%+v: %d %v", tc, attempts, err)
		}
	}
}
