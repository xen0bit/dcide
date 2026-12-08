//go:build dcide_fakemodel

package main

import (
	"context"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/cli"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

// A dcide_fakemodel build answers with internal/fakemodel instead of d1-2B,
// and writes sound down with its fake speech model: the end-to-end tests run
// the real binary, daemon and all, without gigabytes of models. Never
// released.
func init() {
	openModel = func(ctx context.Context, o d1.Options) (cli.Model, error) {
		return fakemodel.Open(ctx, o)
	}
	openSpeech = func(ctx context.Context, o asr.Options) (engine.Transcriber, error) {
		return fakemodel.OpenSpeech(ctx, o)
	}
}
