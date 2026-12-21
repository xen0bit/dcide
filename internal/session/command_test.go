package session

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
)

// TestCurlCommand runs the copied command in a shell, with curl standing in
// for a function that prints the body it is sent: the JSON must arrive as it
// was written, $, \ and ` included, and each file as its bytes.
func TestCurlCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the command is for a POSIX shell")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	pic := filepath.Join(dir, "it's a picture.png")
	if err := os.WriteFile(pic, []byte("\x89PNG not really"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := "costs $HOME `date` \\n \"quoted\"\nEOF"
	body := prompt.Object{
		{Key: "model", Value: "d1-2B"},
		{Key: "state", Value: state},
		{Key: "questions", Value: prompt.Object{{Key: "q", Value: prompt.Object{{Key: "type", Value: "noul"}, {Key: "instructions", Value: "Is it $5?"}}}}},
	}
	for _, files := range [][]CurlFile{nil, {{pic, input.Image}}} {
		cmd, err := CurlCommand("http://127.0.0.1:8080/v1/systemone", true, body, files)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(cmd, `"Authorization: Bearer $DCIDE_API_KEY"`) {
			t.Errorf("no key header:\n%s", cmd)
		}
		out, err := exec.Command("bash", "-c", "curl() { cat; }\n"+cmd).Output()
		if err != nil {
			t.Fatalf("%v\n%s", err, cmd)
		}
		var got struct {
			State     string         `json:"state"`
			Questions map[string]any `json:"questions"`
			Files     []string       `json:"files"`
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if got.State != state || got.Questions["q"].(map[string]any)["instructions"] != "Is it $5?" {
			t.Errorf("sent %q, %v", got.State, got.Questions)
		}
		if len(got.Files) != len(files) {
			t.Fatalf("%d files sent", len(got.Files))
		}
		for _, f := range got.Files {
			data, ok := strings.CutPrefix(f, "data:image/png;base64,")
			raw, err := base64.StdEncoding.DecodeString(data)
			if !ok || err != nil || string(raw) != "\x89PNG not really" {
				t.Errorf("file sent as %.60q (%v)", f, err)
			}
		}
	}
}

func TestCurlMediaType(t *testing.T) {
	for _, c := range []struct {
		f    CurlFile
		want string
	}{
		{CurlFile{"a.PNG", input.Image}, "image/png"},
		{CurlFile{"a.mkv", input.Video}, "video/"},
		{CurlFile{"a.m4a", input.Audio}, "audio/"},
		{CurlFile{"a.mp4", input.Audio}, "audio/mp4"},
	} {
		if got := c.f.MediaType(); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s as %s: %s", c.f.Path, c.f.Kind, got)
		}
	}
}
