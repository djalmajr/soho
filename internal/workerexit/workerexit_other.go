//go:build !((darwin && !ios) || (linux && !android))

package workerexit

import (
	"context"
	"os"
	"time"
)

// claimName mirrors the Unix leaf name so session indexing still compiles on
// unsupported hosts; no root can be claimed there.
const claimName = "claim"

func checkRoot(string) (string, error) { return "", ErrUnsupported }

// Supervise is unavailable where the supervisor has no private local socket
// and no supported child-signal contract. The launcher still compiles.
func Supervise([]string) (int, error) { return 125, ErrUnsupported }

// ReadReceipt is unavailable on this platform.
func ReadReceipt(context.Context, string) (Receipt, error) { return Receipt{}, ErrUnsupported }

// Request is unavailable on this platform.
func Send(context.Context, string, Identity) (bool, error) { return false, ErrUnsupported }

// ReadLegacyCompletion is unavailable where no legacy private socket exists.
func ReadLegacyCompletion(context.Context, string) (LegacyCompletion, error) {
	return LegacyCompletion{}, ErrUnsupported
}

// ReadLegacyReceipt is unavailable on this platform.
func ReadLegacyReceipt(context.Context, string) (Receipt, error) { return Receipt{}, ErrUnsupported }

// SendLegacy is unavailable on this platform.
func SendLegacy(context.Context, string, Identity) (bool, error) { return false, ErrUnsupported }

// LegacyGroupLeaderLive is unavailable on this platform.
func LegacyGroupLeaderLive(context.Context, int) bool { return false }

// WaitLegacyGroupDrained is unavailable without the trusted process snapshot.
func WaitLegacyGroupDrained(context.Context, int, time.Duration) error { return ErrUnsupported }

func owned(os.FileInfo) bool { return false }

func ownedFile(string, os.FileMode) (os.FileInfo, error) { return nil, ErrUnsupported }
