//go:build !((darwin && !ios) || (linux && !android))

package workerexit

import "context"

// Supervise is unavailable where the supervisor has no private local socket
// and no supported child-signal contract. The launcher still compiles.
func Supervise([]string) (int, error) { return 125, ErrUnsupported }

// ReadReceipt is unavailable on this platform.
func ReadReceipt(context.Context, string) (Receipt, error) { return Receipt{}, ErrUnsupported }

// Request is unavailable on this platform.
func Send(context.Context, string, Identity) (bool, error) { return false, ErrUnsupported }
