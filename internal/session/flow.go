package session

import (
	"context"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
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

// AskerModel is the name of the decision model a asks: the daemon's, when
// it answers, else the one s chooses.
func AskerModel(a Asker, s Settings) string {
	if st := a.Daemon(); st != nil {
		return statusModel(st)
	}
	return ModelName(s)
}

// WouldAsk is AskerModel before there is an asker.
func WouldAsk(ctx context.Context, s Settings) string {
	if s.Daemon != DaemonNever {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if st, err := DaemonStatus(ctx, s.Socket); err == nil && st != nil {
			return statusModel(st)
		}
	}
	return ModelName(s)
}

func statusModel(st *daemon.Status) string {
	switch {
	case st.Info != nil && st.Info.Model != "":
		return st.Info.Model
	case st.Options.Model != "":
		return st.Options.Model
	}
	return assets.DefaultDecision() // an older daemon held d1-2B
}

// ModelName is the decision model's name as settings choose it, for
// records.
func ModelName(s Settings) string { return modelName(s.D1.Model) }
