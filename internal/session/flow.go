package session

import (
	"context"
	"sync"

	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
)

// FlowAsk is how a flow's ask nodes are answered by a, with the knobs and
// input options of an ask. Requests are asked one at a time: a test set's
// cases run side by side, but one model answers one request at a time.
func FlowAsk(a Asker, opts engine.Options, in input.Options) flow.AskFunc {
	var mu sync.Mutex
	return func(ctx context.Context, r flow.Request) (*engine.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return a.Ask(ctx, Work{Job: engine.Job{Questions: r.Questions, Sources: r.Sources, Options: opts, Input: in}, Schema: r.Schema})
	}
}

// ModelName is the decision model's name as settings choose it, for
// records.
func ModelName(s Settings) string { return modelName(s.D1.Model) }
