package daemon

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

// startHTTP runs a daemon serving the System One API on a free loopback
// port too.
func startHTTP(t *testing.T, c HTTPConfig) (*running, string) {
	t.Helper()
	return startHTTPFake(t, c, nil)
}

// startHTTPWith is startHTTP with the fake model set up by edit first.
func startHTTPWith(t *testing.T, edit func(*fakemodel.Model)) (*running, string) {
	t.Helper()
	return startHTTPFake(t, HTTPConfig{}, edit)
}

func startHTTPFake(t *testing.T, c HTTPConfig, edit func(*fakemodel.Model)) (*running, string) {
	t.Helper()
	c.Addr = "127.0.0.1:0"
	r := start(t, func(cfg *Config, f *fakemodel.Model) {
		cfg.HTTP = &c
		if edit != nil {
			edit(f)
		}
	})
	st := r.waitReady(t)
	if st.HTTP == "" || strings.HasSuffix(st.HTTP, ":0") {
		t.Fatalf("status http %q", st.HTTP)
	}
	return r, "http://" + st.HTTP
}

type reply struct {
	code int
	body map[string]any
	raw  string
	hdr  http.Header
}

func call(t *testing.T, method, url string, body []byte, hdr map[string]string) reply {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := reply{code: resp.StatusCode, hdr: resp.Header, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func systemone(t *testing.T, base, body string, hdr map[string]string) reply {
	t.Helper()
	return call(t, "POST", base+"/v1/systemone", []byte(body), hdr)
}

// pngBase64 is a small picture.
func pngBase64(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 300, 300))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

const billing = `{"model": "jev-latest", "state": "yes: I was charged twice.", "questions": {"billing": {"type": "noul", "instructions": "Is this message about billing?"}}}`

func TestSystemOneAsk(t *testing.T) {
	r, base := startHTTP(t, HTTPConfig{})
	got := systemone(t, base, billing, nil)
	if got.code != http.StatusOK {
		t.Fatalf("%d %s", got.code, got.raw)
	}
	// TypeSafe's response: model, answers by name, usage.
	want := `{"model":"d1-2B","answers":{"billing":{"noul":0.9,"type":"noul"}},"usage":{"input_tokens":10,"output_tokens":0}}`
	if strings.TrimSpace(got.raw) != want {
		t.Errorf("response\n%s\nwant\n%s", got.raw, want)
	}
	if st := r.fake.Stats().LastState; st != "yes: I was charged twice." {
		t.Errorf("the state read %#v", st)
	}

	// A JSON state keeps its keys' order; every question type is answered.
	body := `{"state": {"zeta": "yes", "alpha": [1, 2]}, "questions": {
		"team": {"type": "choice", "instructions": "Which team?", "criteria": {"billing": null, "shipping": "Parcels"}},
		"mood": {"type": "score", "instructions": "How upset?", "criteria": ["calm", "upset"]},
		"late": {"type": "noul", "instructions": "Is it late?", "criteria": {"true": "It arrived late", "false": "It arrived on time"}}}}`
	got = systemone(t, base, body, nil)
	if got.code != http.StatusOK || !strings.Contains(got.raw, `"answers":{"team":`) || !strings.Contains(got.raw, `"mood":{`) {
		t.Fatalf("%d %s", got.code, got.raw)
	}
	if st, ok := r.fake.Stats().LastState.(prompt.Object); !ok || st[0].Key != "zeta" {
		t.Errorf("the state read %#v", r.fake.Stats().LastState)
	}
}

// TestSystemOneTypeSafeShapes checks what TypeSafe's SDKs send and read:
// instructions and criteria may be objects or lists, and a box answer is
// never null (the SDKs refuse one), though "found" says it was not there.
func TestSystemOneTypeSafeShapes(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{})
	body := `{"model": "jev-latest", "state": "no", "questions": {
		"late": {"type": "noul", "instructions": {"task": "Is it late?"}, "criteria": {"true": ["It arrived", "after the date"]}},
		"team": {"type": "choice", "instructions": ["Which team?"], "criteria": {"billing": {"handles": "charges"}, "shipping": null}},
		"mood": {"type": "score", "instructions": "How upset?", "criteria": [{"level": "calm"}, "upset"]},
		"where": {"type": "box", "instructions": "Where is the parcel?"}}}`
	got := systemone(t, base, body, nil)
	if got.code != http.StatusOK {
		t.Fatalf("%d %s", got.code, got.raw)
	}
	where, _ := got.body["answers"].(map[string]any)["where"].(map[string]any)
	if where["box"] == nil || where["found"] != 0.1 {
		t.Errorf("a box not found: %v", where)
	}
	// llama-server's reading options: taken, and checked.
	opts := `{"state": "x", "questions": {"q": {"type": "noul", "instructions": "Q?"}}, "score_readout": "argmax", "abstain_below": 0.4, "set_size": 4}`
	if got := systemone(t, base, opts, nil); got.code != http.StatusOK {
		t.Errorf("reading options: %d %s", got.code, got.raw)
	}
	for _, bad := range []string{`"score_readout": "mode"`, `"abstain_below": 0`, `"abstain_below": 1.5`, `"set_size": -1`} {
		got := systemone(t, base, `{"state": "x", "questions": {"q": {"type": "noul", "instructions": "Q?"}}, `+bad+`}`, nil)
		if got.code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, got.code, got.raw)
		}
	}
	for _, q := range []string{`{}`, `[]`, `null`, `7`} {
		got := systemone(t, base, `{"state": "x", "questions": {"q": {"type": "noul", "instructions": `+q+`}}}`, nil)
		if got.code != http.StatusBadRequest {
			t.Errorf("instructions %s: %d %s", q, got.code, got.raw)
		}
	}
}

func TestSystemOneMedia(t *testing.T) {
	r, base := startHTTP(t, HTTPConfig{})
	img := pngBase64(t)
	q := `"questions": {"cat": {"type": "noul", "instructions": "Is there a cat in photo?"}}`
	for name, c := range map[string]struct {
		body   string
		pics   int
		state  string // what the state should read as, "" for none
		status int
	}{
		"TypeSafe asset in the state":    {`{"state": {"photo": "ref-1", "note": "see ref-1"}, ` + q + `, "assets": {"ref-1": {"type": "image", "format": "png", "data_base64": "` + img + `"}}}`, 1, `[{photo image 1} {note see image 1}]`, 200},
		"TypeSafe asset in the question": {`{"state": null, "questions": {"cat": {"type": "noul", "instructions": "Is there a cat in ref-9?"}}, "assets": {"ref-9": {"format": "png", "data_base64": "` + img + `"}}}`, 1, "", 200},
		"asset not referenced":           {`{"state": "x", ` + q + `, "assets": {"ref-1": {"format": "png", "data_base64": "` + img + `"}}}`, 0, "", 400},
		"asset in a bad format":          {`{"state": "ref-1", ` + q + `, "assets": {"ref-1": {"format": "gif", "data_base64": "` + img + `"}}}`, 0, "", 400},
		"llama-server images":            {`{"state": "a photo", ` + q + `, "images": ["data:image/png;base64,` + img + `"]}`, 1, "a photo", 200},
		"llama-server chat messages":     {`{"state": {"messages": [{"role": "user", "content": [{"type": "text", "text": "look"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,` + img + `"}}]}]}, ` + q + `}`, 1, `[{messages [[{role user} {content [[{type text} {text look}]]}]]}]`, 200},
		"a URL that is not data":         {`{"state": "x", ` + q + `, "images": ["https://example.com/cat.png"]}`, 0, "", 400},
		"nothing to ask about":           {`{"state": null, ` + q + `}`, 0, "", 400},
		"no questions":                   {`{"state": "x"}`, 0, "", 400},
		"an unknown question type":       {`{"state": "x", "questions": {"q": {"type": "sing"}}}`, 0, "", 400},
	} {
		before := r.fake.Stats().Asks
		got := systemone(t, base, c.body, nil)
		if got.code != c.status {
			t.Errorf("%s: %d %s", name, got.code, got.raw)
			continue
		}
		if c.status != 200 {
			if e, _ := got.body["error"].(map[string]any); e["type"] != "invalid_request_error" || got.body["detail"] == "" {
				t.Errorf("%s: the error reads %s", name, got.raw)
			}
			if r.fake.Stats().Asks != before {
				t.Errorf("%s: the model was asked", name)
			}
			continue
		}
		st := r.fake.Stats()
		if st.LastMedia != c.pics {
			t.Errorf("%s: %d pictures reached the model, want %d", name, st.LastMedia, c.pics)
		}
		if c.state != "" && fmt.Sprint(st.LastState) != c.state {
			t.Errorf("%s: the state read %v, want %s", name, st.LastState, c.state)
		}
	}
}

func TestSystemOneEncodings(t *testing.T) {
	r, base := startHTTP(t, HTTPConfig{})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(billing))
	_ = zw.Close()
	enc, _ := zstd.NewWriter(nil)
	zs := enc.EncodeAll([]byte(billing), nil)
	for name, c := range map[string]struct {
		body []byte
		enc  string
		code int
	}{
		"gzip":   {gz.Bytes(), "gzip", 200},
		"zstd":   {zs, "zstd", 200},
		"brotli": {[]byte(billing), "br", http.StatusUnsupportedMediaType},
	} {
		got := call(t, "POST", base+"/v1/systemone", c.body, map[string]string{"Content-Encoding": c.enc})
		if got.code != c.code {
			t.Errorf("%s: %d %s", name, got.code, got.raw)
		}
	}

	// TypeSafe's multipart form: the JSON in "request", each image in a part.
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("request", `{"state": {"photo": "pic"}, "questions": {"cat": {"type": "noul", "instructions": "A cat?"}}, "assets": {"pic": {"type": "image", "part": "file0"}}}`)
	fw, _ := mw.CreateFormFile("file0", "cat.png")
	raw, _ := base64.StdEncoding.DecodeString(pngBase64(t))
	_, _ = fw.Write(raw)
	_ = mw.Close()
	got := call(t, "POST", base+"/v1/systemone", form.Bytes(), map[string]string{"Content-Type": mw.FormDataContentType()})
	if got.code != http.StatusOK || r.fake.Stats().LastMedia != 1 {
		t.Errorf("multipart: %d %s (%d pictures)", got.code, got.raw, r.fake.Stats().LastMedia)
	}
}

func TestSystemOneModelsAndHealth(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{})
	got := call(t, "GET", base+"/v1/models", nil, nil)
	data, _ := got.body["data"].([]any)
	models, _ := got.body["models"].([]any)
	if got.code != 200 || len(data) != 1 || len(models) != 1 {
		t.Fatalf("models: %d %s", got.code, got.raw)
	}
	m := data[0].(map[string]any)
	if m["id"] != ModelID || m["object"] != "model" || !strings.Contains(fmt.Sprint(m["architecture"]), "decisions") {
		t.Errorf("llama-server's entry: %v", m)
	}
	if n := models[0].(map[string]any); n["name"] != ModelID {
		t.Errorf("TypeSafe's entry: %v", n)
	}
	for _, p := range []string{"/health", "/v1/health"} {
		if h := call(t, "GET", base+p, nil, nil); h.code != 200 || h.body["status"] != "ok" {
			t.Errorf("%s: %d %s", p, h.code, h.raw)
		}
	}
	if nf := call(t, "POST", base+"/v1/ask", []byte(billing), nil); nf.code != http.StatusNotFound {
		t.Errorf("dcide's own /v1/ask over HTTP: %d", nf.code)
	}
}

func TestSystemOneRefuses(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{AllowOrigins: []string{"https://app.example"}, MaxBody: 4 << 10})
	big := strings.Replace(billing, "I was charged twice.", strings.Repeat("x", 8<<10), 1)
	for name, c := range map[string]struct {
		body string
		hdr  map[string]string
		code int
	}{
		"another web page":                 {billing, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		"a name pointing here (rebinding)": {billing, map[string]string{"Host": "evil.example:80"}, http.StatusForbidden},
		"a form post":                      {billing, map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		"too large":                        {big, nil, http.StatusRequestEntityTooLarge},
	} {
		if got := systemone(t, base, c.body, c.hdr); got.code != c.code {
			t.Errorf("%s: %d %s, want %d", name, got.code, got.raw, c.code)
		}
	}
	got := systemone(t, base, billing, map[string]string{"Origin": "https://app.example"})
	if got.code != http.StatusOK || got.hdr.Get("Access-Control-Allow-Origin") != "https://app.example" {
		t.Errorf("allowed origin: %d %v", got.code, got.hdr)
	}
	pre := call(t, "OPTIONS", base+"/v1/systemone", nil, map[string]string{"Origin": "https://app.example", "Access-Control-Request-Method": "POST"})
	if pre.code != http.StatusNoContent || !strings.Contains(pre.hdr.Get("Access-Control-Allow-Headers"), "TypeSafe-Danger-Zone-Images") {
		t.Errorf("preflight: %d %v", pre.code, pre.hdr)
	}
}

func TestSystemOneAPIKeys(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{APIKeys: []string{"k1", "k2"}})
	for _, auth := range []string{"", "Bearer wrong", "k1"} {
		got := systemone(t, base, billing, map[string]string{"Authorization": auth})
		if e, _ := got.body["error"].(map[string]any); got.code != http.StatusUnauthorized || e["type"] != "authentication_error" {
			t.Errorf("auth %q: %d %s", auth, got.code, got.raw)
		}
	}
	// With a key, any Host will do: the key is what keeps others out.
	for _, k := range []string{"k1", "k2"} {
		if got := systemone(t, base, billing, map[string]string{"Authorization": "Bearer " + k, "Host": "dcide.internal:8080"}); got.code != http.StatusOK {
			t.Errorf("key %s: %d %s", k, got.code, got.raw)
		}
	}
	// Health is public, as llama-server's is.
	if h := call(t, "GET", base+"/health", nil, nil); h.code != http.StatusOK {
		t.Errorf("health without a key: %d", h.code)
	}
	if m := call(t, "GET", base+"/v1/models", nil, nil); m.code != http.StatusUnauthorized {
		t.Errorf("models without a key: %d", m.code)
	}
}

func TestHTTPCheck(t *testing.T) {
	for _, c := range []struct {
		cfg HTTPConfig
		ok  bool
	}{
		{HTTPConfig{Addr: "127.0.0.1:8080"}, true},
		{HTTPConfig{Addr: "localhost:8080"}, true},
		{HTTPConfig{Addr: "[::1]:8080"}, true},
		{HTTPConfig{Addr: ":8080"}, false},
		{HTTPConfig{Addr: "0.0.0.0:8080"}, false},
		{HTTPConfig{Addr: "0.0.0.0:8080", APIKeys: []string{"k"}}, true},
		{HTTPConfig{Addr: "8080"}, false},
		{HTTPConfig{Addr: "127.0.0.1:8080", AllowOrigins: []string{"example.com"}}, false},
		{HTTPConfig{Addr: "127.0.0.1:8080", AllowOrigins: []string{"*", "http://localhost:3000"}}, true},
	} {
		if err := c.cfg.Check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.cfg, err)
		}
	}
}

func TestSystemOneModelChoice(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{})
	got := call(t, "GET", base+"/v1/models", nil, nil)
	avail, _ := got.body["available"].([]any)
	if len(avail) < 2 {
		t.Fatalf("available: %s", got.raw)
	}
	first := avail[0].(map[string]any)
	if first["id"] != "d1-2B" || first["loaded"] != true {
		t.Errorf("the loaded model: %v", first)
	}
	// The loaded model's name, case aside, and a client's own name are
	// served; another pinned model is a conflict.
	for _, m := range []string{"d1-2B", "D1-2b", "jev-latest", ""} {
		body := strings.Replace(billing, `"jev-latest"`, strconv.Quote(m), 1)
		if got := systemone(t, base, body, nil); got.code != http.StatusOK {
			t.Errorf("model %q: %d %s", m, got.code, got.raw)
		}
	}
	body := strings.Replace(billing, `"jev-latest"`, `"d1-omni-2B"`, 1)
	if got := systemone(t, base, body, nil); got.code != http.StatusConflict || !strings.Contains(got.raw, "dcide load --model d1-omni-2B") {
		t.Errorf("another model: %d %s", got.code, got.raw)
	}
}

func TestSystemOneTextOnlyModel(t *testing.T) {
	// A model that reads text only: a picture is a bad request, not a fault.
	_, base := startHTTPWith(t, func(f *fakemodel.Model) { f.Name, f.Modalities = "gliner", []string{"text"} })
	pic := `{"state": "a cat", "images": ["data:image/png;base64,` + pngBase64(t) + `"], "questions": {"cat": {"type": "noul", "instructions": "A cat?"}}}`
	if got := systemone(t, base, pic, nil); got.code != http.StatusBadRequest || !strings.Contains(got.raw, "gliner reads text only") {
		t.Errorf("a picture for a text-only model: %d %s", got.code, got.raw)
	}
	got := call(t, "GET", base+"/v1/models", nil, nil)
	if !strings.Contains(fmt.Sprint(got.body["data"]), "input_modalities:[text]") || !strings.Contains(fmt.Sprint(got.body["data"]), "id:gliner") {
		t.Errorf("a text-only model: %s", got.raw)
	}
	if got := systemone(t, base, billing, nil); got.code != http.StatusOK || !strings.Contains(got.raw, `"model":"gliner"`) {
		t.Errorf("text: %d %s", got.code, got.raw)
	}
}
