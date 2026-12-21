package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeHTTPFlags(t *testing.T) {
	isolate(t)
	t.Setenv("DCIDE_HTTP", "")
	t.Setenv("DCIDE_API_KEY", "")
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("# keys\ns3cret\n\nother\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		env  string
		want string // the address, "" for none, "!" for an error
	}{
		{nil, "", ""},
		{[]string{"--http", "127.0.0.1:8080"}, "", "127.0.0.1:8080"},
		{nil, "localhost:9000", "localhost:9000"},
		{[]string{"--http", "0.0.0.0:8080"}, "", "!"},
		{[]string{"--http", "0.0.0.0:8080", "--api-key-file", tok}, "", "0.0.0.0:8080"},
		{[]string{"--http", "0.0.0.0:8080", "--api-key-file", empty}, "", "!"},
		{[]string{"--api-key-file", tok}, "", "!"},
		{[]string{"--http", "127.0.0.1:8080", "--http-max-body", "0"}, "", "!"},
	} {
		t.Setenv("DCIDE_HTTP", c.env)
		fs, f := newServeFlags("serve")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		hc, err := f.http()
		got := ""
		switch {
		case err != nil:
			got = "!"
		case hc != nil:
			got = hc.Addr
		}
		if got != c.want {
			t.Errorf("%v (DCIDE_HTTP %q): %q, %v; want %q", c.args, c.env, got, err, c.want)
		}
		if hc != nil && strings.Contains(strings.Join(c.args, " "), tok) && strings.Join(hc.APIKeys, ",") != "s3cret,other" {
			t.Errorf("the key file was read as %q", hc.APIKeys)
		}
	}
}

func TestAPIKeysFromTheEnvironment(t *testing.T) {
	isolate(t)
	t.Setenv("DCIDE_HTTP", "0.0.0.0:8080")
	t.Setenv("DCIDE_API_KEY", "a, b,,")
	fs, f := newServeFlags("serve")
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	hc, err := f.http()
	if err != nil || strings.Join(hc.APIKeys, ",") != "a,b" {
		t.Errorf("%+v, %v", hc, err)
	}
}

func TestServeWebFlag(t *testing.T) {
	isolate(t)
	t.Setenv("DCIDE_HTTP", "")
	t.Setenv("DCIDE_API_KEY", "")
	for _, c := range []struct {
		args []string
		env  string
		want string // "on", "off", or "!" for an error
	}{
		{[]string{"--http", "127.0.0.1:8080"}, "", "on"},
		{[]string{"--http", "127.0.0.1:8080"}, "1", "on"},
		{[]string{"--http", "127.0.0.1:8080", "--no-web"}, "", "off"},
		{[]string{"--http", "127.0.0.1:8080"}, "0", "off"},
		{[]string{"--http", "127.0.0.1:8080"}, "Off", "off"},
		{[]string{"--http", "127.0.0.1:8080"}, "false", "off"},
		{[]string{"--no-web"}, "", "!"},
	} {
		t.Setenv("DCIDE_WEB", c.env)
		fs, f := newServeFlags("serve")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		hc, err := f.http()
		got := "!"
		if err == nil && hc != nil {
			got = map[bool]string{true: "on", false: "off"}[hc.Web]
		}
		if got != c.want {
			t.Errorf("%v (DCIDE_WEB %q): %s, %v; want %s", c.args, c.env, got, err, c.want)
		}
	}
}
