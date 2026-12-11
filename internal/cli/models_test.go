package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/config"
	"github.com/xen0bit/dcide/internal/daemon"
)

// runKept is Main in the environment the test set, without isolating it
// again, so one config file lasts the test.
func runKept(args ...string) result {
	var out, errb bytes.Buffer
	code := Main(args, Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Version: "test"})
	return result{code: code, stdout: out.String(), stderr: errb.String()}
}

func TestModelsUse(t *testing.T) {
	isolate(t)
	cache := t.TempDir()
	list := func() map[string]map[string]any {
		t.Helper()
		r := runKept("models", "--json", "--cache-dir", cache)
		if r.code != ExitOK {
			t.Fatalf("models: %d %s", r.code, r.stderr)
		}
		var out struct {
			ASRModels []map[string]any `json:"asr_models"`
		}
		if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
			t.Fatal(err)
		}
		m := map[string]map[string]any{}
		for _, v := range out.ASRModels {
			m[v["name"].(string)] = v
		}
		return m
	}
	m := list()
	if m["cohere-transcribe-2"]["selected"] != true || m["cohere-transcribe-2-nano"]["selected"] != false || m["cohere-transcribe-2-nano"]["cached"] != false {
		t.Fatalf("before: %v", m)
	}
	r := runKept("models", "use", "cohere-transcribe-2-nano")
	if r.code != ExitOK || !strings.Contains(r.stderr, "cohere-transcribe-2-nano from now on") {
		t.Fatalf("use: %d %s", r.code, r.stderr)
	}
	if c := config.Get(); c.ASRModel != "cohere-transcribe-2-nano" {
		t.Errorf("saved %+v", c)
	}
	if a := asr.OptionsFromEnv(); a.Model != "cohere-transcribe-2-nano" {
		t.Errorf("the speech options do not follow it: %q", a.Model)
	}
	if m := list(); m["cohere-transcribe-2-nano"]["selected"] != true {
		t.Errorf("after: %v", m)
	}
	t.Setenv("DCIDE_ASR_MODEL", "cohere-transcribe-2")
	if m := list(); m["cohere-transcribe-2"]["selected"] != true {
		t.Errorf("the environment does not beat the config: %v", m)
	}
	t.Setenv("DCIDE_ASR_MODEL", "")
	r = runKept("models", "--asr-model", "cohere-transcribe-2", "--json")
	if !strings.Contains(r.stdout, `"name": "cohere-transcribe-2",`) || strings.Count(r.stdout, `"selected": true`) != 1 {
		t.Errorf("--asr-model: %s", r.stdout)
	}
	if r := runKept("models", "use", "--reset"); r.code != ExitOK {
		t.Fatalf("reset: %d %s", r.code, r.stderr)
	}
	raw, _ := os.ReadFile(config.Path())
	if strings.TrimSpace(string(raw)) != "{}" {
		t.Errorf("reset left %s", raw)
	}
	for _, args := range [][]string{{"models", "use"}, {"models", "use", "whisper"}, {"models", "pick"}, {"models", "--reset"}} {
		if r := runKept(args...); r.code != ExitError {
			t.Errorf("%v: %d %s", args, r.code, r.stderr)
		}
	}
	if r := runKept("fetch", "--asr-model", "whisper"); r.code != ExitError || !strings.Contains(r.stderr, "cohere-transcribe-2-nano") {
		t.Errorf("an unknown --asr-model: %d %s", r.code, r.stderr)
	}
}

func TestCompatibleASR(t *testing.T) {
	isolate(t)
	nano := &daemon.Status{Options: daemon.ModelOptions{ASRModel: "cohere-transcribe-2-nano"}}
	old := &daemon.Status{}
	explicit := map[string]bool{"asr-model": true}
	if err := compatibleASR(nano, asr.Options{}, nil); err != nil {
		t.Errorf("not explicit: %v", err)
	}
	if err := compatibleASR(nano, asr.Options{Model: "cohere-transcribe-2-nano"}, explicit); err != nil {
		t.Errorf("the same: %v", err)
	}
	if err := compatibleASR(nano, asr.Options{Model: ""}, explicit); err == nil || !strings.Contains(err.Error(), "dcide unload") {
		t.Errorf("another: %v", err)
	}
	if err := compatibleASR(old, asr.Options{Model: "cohere-transcribe-2"}, explicit); err == nil {
		t.Error("a daemon that does not say which it holds served an explicit model")
	}
}
