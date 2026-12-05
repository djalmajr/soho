package hc

import (
	"context"
	"errors"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// ErrNoLabelPair is the client result for a label pair without the k=v form.
var ErrNoLabelPair = errors.New("hc label: a label pair must be key=value")

// Label sets labels on one terminal: `hc label <target> k=v...`. It runs
// through the client's launcher like every other hc call, with --json placed
// like every other client call; the stdout is not consumed (the caller
// verifies a set label by reading it back). A missing binary is
// ErrNotInstalled; every other non-zero exit is an *Error decoded from the
// stderr. At least one k=v pair is required.
func Label(ctx context.Context, env platform.Env, target string, pairs ...string) error {
	return New(env).Label(ctx, target, pairs...)
}

// Label is Client.Label: `hc label <target> k=v...` with at least one pair.
func (c *Client) Label(ctx context.Context, target string, pairs ...string) error {
	if target == "" {
		return errors.New("hc label: no terminal named")
	}
	if len(pairs) == 0 {
		return errors.New("hc label: no label pair given")
	}
	for _, pair := range pairs {
		if pair == "" || !strings.Contains(pair, "=") {
			return ErrNoLabelPair
		}
	}
	args := make([]string, 0, len(pairs)+2)
	args = append(args, "label", target)
	args = append(args, pairs...)
	_, err := c.Run(ctx, args...)
	return err
}
