package deciders

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/session"
)

// Kinds of model spec.
const (
	KindLocal    = "local"
	KindTypeSafe = "typesafe"
	KindHTTP     = "http"
	KindFake     = "fake"
	KindHuman    = "human"
)

// Spec is a parsed model spec:
//
//	local, local/<model>, dcide/<model>, or a dcide model name (d1-2B):
//	    dcide's own model, here or in the daemon
//	typesafe/<id>                 TypeSafe's API (TYPESAFE_API_KEY, TYPESAFE_BASE_URL)
//	http://host:port[#model]      any System One API: llama-server, dcide load --http
//	fake/<policy>                 a fake: yes, no, first, last, random, random-<seed>
//	human                         you answer each request
type Spec struct {
	Kind string
	// Model is the local model, TypeSafe id, server's model or fake policy.
	Model string
	// URL is an http spec's base URL.
	URL string
}

// String is the spec as a run records its model.
func (s Spec) String() string {
	switch s.Kind {
	case KindLocal:
		if s.Model == "" {
			return "dcide/" + assets.DefaultDecision()
		}
		return "dcide/" + s.Model
	case KindTypeSafe:
		return "typesafe/" + s.Model
	case KindHTTP:
		if s.Model != "" {
			return s.URL + "#" + s.Model
		}
		return s.URL
	case KindFake:
		return "fake/" + s.Model
	case KindHuman:
		return "human/you"
	}
	return s.Kind
}

// Remote reports a spec whose requests may cost money.
func (s Spec) Remote() bool { return s.Kind == KindTypeSafe || s.Kind == KindHTTP }

// ParseSpec reads a model spec.
func ParseSpec(spec string) (Spec, error) {
	s := strings.TrimSpace(spec)
	switch {
	case s == "" || s == "local" || s == "dcide":
		return Spec{Kind: KindLocal}, nil
	case s == "human" || strings.HasPrefix(s, "human/"):
		return Spec{Kind: KindHuman}, nil
	case strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://"):
		u, model, _ := strings.Cut(s, "#")
		return Spec{Kind: KindHTTP, URL: strings.TrimRight(u, "/"), Model: model}, nil
	}
	provider, rest, ok := strings.Cut(s, "/")
	if !ok {
		if assets.IsDecisionVariant(s) {
			name, _, err := assets.DecisionVariantOf(s)
			if err != nil {
				return Spec{}, err
			}
			return Spec{Kind: KindLocal, Model: name}, nil
		}
		return Spec{}, fmt.Errorf("a model is local, a dcide model (%s), typesafe/<id>, an http:// URL, fake/<policy> or human, not %q", strings.Join(assets.DecisionVariants(), ", "), spec)
	}
	switch provider {
	case "local", "dcide":
		if rest == "" {
			return Spec{Kind: KindLocal}, nil
		}
		name, _, err := assets.DecisionVariantOf(rest)
		if err != nil {
			return Spec{}, err
		}
		return Spec{Kind: KindLocal, Model: name}, nil
	case "typesafe":
		if rest == "" {
			return Spec{}, fmt.Errorf("typesafe/<id> names a model, such as typesafe/jev-latest")
		}
		return Spec{Kind: KindTypeSafe, Model: rest}, nil
	case "fake":
		if _, err := FakeNamed(rest); err != nil {
			return Spec{}, err
		}
		return Spec{Kind: KindFake, Model: rest}, nil
	}
	return Spec{}, fmt.Errorf("no model provider %q: a model is local, a dcide model, typesafe/<id>, an http:// URL, fake/<policy> or human", provider)
}

// Env is what opening a spec needs from its caller.
type Env struct {
	// LocalAsker opens dcide's own model by name ("" for the default).
	LocalAsker func(model string) (session.Asker, error)
	// Human answers for a person; Terminal on stdin when nil.
	Human Asker
	// Getenv reads the environment; os.Getenv when nil.
	Getenv func(string) string
	// APIKeyEnv names the variable that holds the API key, overriding the
	// provider's own (TYPESAFE_API_KEY, DCIDE_API_KEY for http).
	APIKeyEnv string
	// APIKey, when set, is the key itself (from the GUI's keyring).
	APIKey string
	// Window overrides the model's window when > 0.
	Window int
	// PricePerMTok prices a remote model's input tokens.
	PricePerMTok float64
	Client       *http.Client
}

// Open opens the decider a spec names. close frees it.
func Open(spec Spec, env Env) (d harness.Decider, closeFn func(), err error) {
	getenv := env.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	key := func(provider string) (string, error) {
		if env.APIKey != "" {
			return env.APIKey, nil
		}
		if env.APIKeyEnv != "" {
			k := strings.TrimSpace(getenv(env.APIKeyEnv))
			if k == "" {
				return "", fmt.Errorf("the environment variable %s holds no API key", env.APIKeyEnv)
			}
			return k, nil
		}
		return strings.TrimSpace(getenv(provider)), nil
	}
	nop := func() {}
	switch spec.Kind {
	case KindLocal:
		if env.LocalAsker == nil {
			return nil, nop, fmt.Errorf("dcide's own model is not available here")
		}
		a, err := env.LocalAsker(spec.Model)
		if err != nil {
			return nil, nop, err
		}
		l := &Local{Asker: a, Name: spec.String(), Tokens: env.Window}
		return l, l.Close, nil
	case KindTypeSafe:
		k, err := key("TYPESAFE_API_KEY")
		if err != nil {
			return nil, nop, err
		}
		if k == "" {
			return nil, nop, fmt.Errorf("typesafe/%s needs an API key: set TYPESAFE_API_KEY, or name another variable with --api-key-env", spec.Model)
		}
		base := getenv("TYPESAFE_BASE_URL")
		if base == "" {
			base = TypeSafeURL
		}
		return &SystemOne{BaseURL: base, ModelID: spec.Model, Name: spec.String(), APIKey: k, Tokens: env.Window, PricePerMTok: env.PricePerMTok, Client: env.Client}, nop, nil
	case KindHTTP:
		k, err := key("DCIDE_API_KEY")
		if err != nil {
			return nil, nop, err
		}
		if i := strings.IndexByte(k, ','); i >= 0 {
			k = k[:i] // DCIDE_API_KEY may list several; any one of them opens the door
		}
		return &SystemOne{BaseURL: spec.URL, ModelID: spec.Model, Name: spec.String(), APIKey: k, Tokens: env.Window, PricePerMTok: env.PricePerMTok, Client: env.Client}, nop, nil
	case KindFake:
		f, err := FakeNamed(spec.Model)
		if err != nil {
			return nil, nop, err
		}
		if env.Window > 0 {
			f.Tokens = env.Window
		}
		return f, nop, nil
	case KindHuman:
		ask := env.Human
		if ask == nil {
			ask = Terminal(os.Stdin, os.Stderr)
		}
		return &Human{Ask: ask}, nop, nil
	}
	return nil, nop, fmt.Errorf("a model spec of kind %q", spec.Kind)
}
