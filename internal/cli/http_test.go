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

func TestServeActivityFlag(t *testing.T) {
	isolate(t)
	t.Setenv("DCIDE_HTTP", "")
	t.Setenv("DCIDE_API_KEY", "")
	const addr = "127.0.0.1:8080"
	for _, c := range []struct {
		args []string
		env  string
		want string // "on", "off", or "!" for an error
	}{
		{[]string{"--http", addr}, "", "off"},
		{[]string{"--http", addr, "--http-activity"}, "", "on"},
		{[]string{"--http", addr}, "1", "on"},
		{[]string{"--http", addr}, "0", "off"},
		{[]string{"--http", addr, "--http-activity", "--http-public"}, "", "!"},
		{[]string{"--http", addr, "--http-activity", "--no-web"}, "", "!"},
		{[]string{"--http-activity"}, "", "!"},
	} {
		t.Setenv("DCIDE_HTTP_ACTIVITY", c.env)
		fs, f := newServeFlags("serve")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		hc, err := f.http()
		got := "!"
		if err == nil && hc != nil {
			got = map[bool]string{true: "on", false: "off"}[hc.Activity]
		}
		if got != c.want {
			t.Errorf("%v (DCIDE_HTTP_ACTIVITY %q): %s, %v; want %s", c.args, c.env, got, err, c.want)
		}
	}
}

func TestServePublicFlags(t *testing.T) {
	isolate(t)
	t.Setenv("DCIDE_HTTP", "")
	t.Setenv("DCIDE_API_KEY", "")
	t.Setenv("DCIDE_HTTP_MODEL_CHANGES", "")
	parse := func(args ...string) (*serveFlags, error) {
		fs, f := newServeFlags("serve")
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		_, err := f.http()
		return f, err
	}
	// Public lets a listener beyond loopback go without a key.
	fs, f := newServeFlags("serve")
	_ = fs.Parse([]string{"--http", "0.0.0.0:8080", "--http-public"})
	hc, err := f.http()
	if err != nil || !hc.Public || hc.AllowModelChanges || hc.AllowConverters {
		t.Fatalf("--http-public: %+v, %v", hc, err)
	}
	if _, err := parse("--http", "0.0.0.0:8080", "--http-public", "--mcp"); err == nil {
		t.Error("public MCP without a key was allowed")
	}
	if _, err := parse("--http-public"); err == nil {
		t.Error("--http-public without --http was taken")
	}
	if _, err := parse("--http", "127.0.0.1:8080", "--http-max-media", "0"); err == nil {
		t.Error("--http-max-media 0 was taken")
	}
	// Model changes and converters are the operator's to turn on.
	fs, f = newServeFlags("serve")
	_ = fs.Parse([]string{"--http", "127.0.0.1:8080", "--http-allow-converters", "--http-max-queue", "0", "--http-rate", "0"})
	if hc, err = f.http(); err != nil || !hc.AllowConverters || hc.AllowModelChanges || hc.MaxQueue >= 0 || hc.RatePerMinute >= 0 {
		t.Errorf("%+v, %v", hc, err)
	}
	t.Setenv("DCIDE_HTTP_MODEL_CHANGES", "1")
	fs, f = newServeFlags("serve")
	_ = fs.Parse([]string{"--http", "127.0.0.1:8080"})
	if hc, err = f.http(); err != nil || !hc.AllowModelChanges {
		t.Errorf("DCIDE_HTTP_MODEL_CHANGES=1: %+v, %v", hc, err)
	}
}

func TestServeLogFlags(t *testing.T) {
	for _, c := range []struct {
		format, level string
		ok            bool
	}{
		{"text", "info", true}, {"json", "debug", true}, {"JSON", "warn", true},
		{"xml", "info", false}, {"text", "loud", false},
	} {
		f := &serveFlags{logFormat: c.format, logLevel: c.level}
		var b strings.Builder
		l, err := f.logger(&b)
		if (err == nil) != c.ok {
			t.Errorf("%s/%s: %v", c.format, c.level, err)
			continue
		}
		if l != nil {
			l.Warn("hello", "k", 1)
			if !strings.Contains(b.String(), "hello") {
				t.Errorf("%s: %q", c.format, b.String())
			}
		}
	}
}
