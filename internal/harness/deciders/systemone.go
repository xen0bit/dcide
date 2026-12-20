package deciders

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/harness"
)

// TypeSafeURL is TypeSafe's API, which TYPESAFE_BASE_URL replaces.
const TypeSafeURL = "https://api.typesafe.ai"

// SystemOne asks a System One API over HTTP: TypeSafe's POST /v1/systemone,
// as TypeSafe, llama-server and `dcide load --http` serve it.
type SystemOne struct {
	// BaseURL is the API's root, such as http://127.0.0.1:8080.
	BaseURL string
	// ModelID is the request's model; "" lets the server choose.
	ModelID string
	// Name is the model as runs record it, such as typesafe/jev-latest.
	Name   string
	APIKey string
	// Tokens is the model's window; 32768 when 0.
	Tokens int
	// PricePerMTok is US dollars per million input tokens, for the cost
	// that totals and budgets count; 0 when unknown.
	PricePerMTok float64
	Client       *http.Client
	// Retries is how many times a request that failed for want of the
	// server (a 5xx or 429, or no connection) is sent again; 2 when 0.
	Retries int
	Now     func() time.Time
}

// Model is the model's name.
func (s *SystemOne) Model() string { return s.Name }

// Window is the model's window.
func (s *SystemOne) Window() int {
	if s.Tokens > 0 {
		return s.Tokens
	}
	return 32768
}

// CharsPerToken is 3.
func (s *SystemOne) CharsPerToken() float64 { return 3 }

func (s *SystemOne) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type s1asset struct {
	Type       string `json:"type"`
	Format     string `json:"format"`
	DataBase64 string `json:"data_base64"`
}

// Decide sends the request.
func (s *SystemOne) Decide(ctx context.Context, req harness.Request) (harness.Result, error) {
	start := s.now()
	parts := strings.SplitN(s.Name, "/", 2)
	res := harness.Result{API: "systemone", Provider: parts[0], Model: s.Name, Timestamp: start.UnixMilli(), Answers: harness.Answers{}}
	fail := func(msg string) (harness.Result, error) {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.StopReason, res.ErrorMessage = harness.StopError, msg
		res.TooLong = harness.TooLongMessage(msg)
		res.Milliseconds = float64(s.now().Sub(start).Microseconds()) / 1000
		return res, nil
	}
	schema, err := SchemaOf(req.Questions)
	if err != nil {
		return fail(err.Error())
	}
	body := harness.Object{}
	if s.ModelID != "" {
		body = body.With("model", s.ModelID)
	}
	state := req.State
	if len(req.Images) > 0 {
		// TypeSafe assets, each named in the state where it is read.
		assets := map[string]s1asset{}
		refs := []string{}
		for i, im := range req.Images {
			name := fmt.Sprintf("image_%d", i+1)
			format := strings.TrimPrefix(im.MimeType, "image/")
			if format == "" || format == im.MimeType {
				format = "png"
			}
			assets[name] = s1asset{Type: "image", Format: format, DataBase64: base64.StdEncoding.EncodeToString(im.Data)}
			refs = append(refs, name)
		}
		body = body.With("assets", assets)
		state = harness.Object{}.With("state", req.State).With("images", refs)
	}
	body = body.With("state", state).With("questions", json.RawMessage(schema))
	b, err := json.Marshal(body)
	if err != nil {
		return fail(err.Error())
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	retries := s.Retries
	if retries == 0 {
		retries = 2
	}
	var resp *http.Response
	var data []byte
	for attempt := 0; ; attempt++ {
		hr, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.BaseURL, "/")+"/v1/systemone", bytes.NewReader(b))
		if err != nil {
			return fail(err.Error())
		}
		hr.Header.Set("Content-Type", "application/json")
		if s.APIKey != "" {
			hr.Header.Set("Authorization", "Bearer "+s.APIKey)
		}
		resp, err = client.Do(hr)
		if err == nil {
			data, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
			_ = resp.Body.Close()
		}
		retry := err != nil || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !retry || attempt >= retries || ctx.Err() != nil {
			if err != nil {
				return fail(err.Error())
			}
			break
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
		}
	}
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Sprintf("%s: %s", resp.Status, errorText(data)))
	}
	var out struct {
		Answers json.RawMessage `json:"answers"`
		Usage   struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return fail("the reply is not JSON: " + err.Error())
	}
	answers, err := ParseAnswers(req.Questions, out.Answers)
	if err != nil {
		return fail(err.Error())
	}
	res.StopReason, res.Answers = harness.StopOK, answers
	cost := float64(out.Usage.InputTokens) * s.PricePerMTok / 1e6
	res.Usage = &harness.Usage{Input: out.Usage.InputTokens, Output: out.Usage.OutputTokens, TotalTokens: out.Usage.InputTokens + out.Usage.OutputTokens, Cost: harness.UsageUSD{Input: cost, Total: cost}}
	res.Milliseconds = float64(s.now().Sub(start).Microseconds()) / 1000
	return res, nil
}

// errorText is an API error's message: TypeSafe's detail, llama-server's
// error.message, or the body.
func errorText(b []byte) string {
	var e struct {
		Detail any `json:"detail"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil {
		if e.Error.Message != "" {
			return e.Error.Message
		}
		if s, ok := e.Detail.(string); ok && s != "" {
			return s
		}
		if e.Detail != nil {
			d, _ := json.Marshal(e.Detail)
			return string(d)
		}
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}
