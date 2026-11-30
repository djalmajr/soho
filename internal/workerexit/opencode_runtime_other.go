//go:build !((darwin && !ios) || (linux && !android))

package workerexit

import (
	"context"
	"time"
)

type OpenCodeLaunch struct {
	Root     string
	Program  string
	Args     []string
	Cwd      string
	Env      map[string]string
	Terminal string
	Nonce    string
	Startup  time.Duration
	Close    time.Duration
}

type OpenCodeReady struct {
	Version  int    `json:"version"`
	Terminal string `json:"terminal"`
	Nonce    string `json:"nonce"`
	PID      int    `json:"pid"`
}

type OpenCodeRuntime struct{}

func (*OpenCodeRuntime) URL() string { return "" }

func (*OpenCodeRuntime) Ready() (OpenCodeReady, bool) { return OpenCodeReady{}, false }

func StartOpenCode(context.Context, OpenCodeLaunch) (*OpenCodeRuntime, error) {
	return nil, ErrUnsupported
}

func (*OpenCodeRuntime) RequestExit(string, string, int) error { return ErrUnsupported }

func (*OpenCodeRuntime) Wait(context.Context) error { return ErrUnsupported }

func (*OpenCodeRuntime) Await() error { return ErrUnsupported }

func (*OpenCodeRuntime) Rollback() {}
