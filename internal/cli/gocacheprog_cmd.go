package cli

import (
	"fmt"
	"os"

	"github.com/djalmajr/soho/internal/gocacheprog"
	"github.com/djalmajr/soho/internal/platform"
)

const gocacheprogUsage = "usage: gocacheprog --private <dir> --shared <dir>"

// runGocacheprog is the internal GOCACHEPROG child: go starts it with the
// given private and shared cache directories and speaks line-delimited JSON
// on stdin/stdout. It is documented as internal; mutation-run sets it up.
func runGocacheprog(args []string) int {
	var private, shared string
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--private", "--shared":
			if seen[args[i]] || i+1 >= len(args) || args[i+1] == "" {
				_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", gocacheprogUsage)
				return 2
			}
			seen[args[i]] = true
			i++
			if args[i-1] == "--private" {
				private = args[i]
			} else {
				shared = args[i]
			}
		default:
			_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", gocacheprogUsage)
			return 2
		}
	}
	if private == "" || shared == "" {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", gocacheprogUsage)
		return 2
	}
	return gocacheprog.Run(os.Stdin, os.Stdout, os.Stderr, private, shared)
}
