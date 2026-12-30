//go:build !windows

package queue

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
)

// WeightsUsage is the one-line usage for `soho queue weights`.
const WeightsUsage = "usage: soho queue weights [--json]"

// weightsCmd executes `soho queue weights [--json]`. It only reads:
// it creates nothing, and it runs under SOHO_NOWRITE=1.
func weightsCmd(args []string, opts RunConfig, stdout, stderr io.Writer) int {
	jsonOut, problem := parseWeightsArgs(args)
	if problem != "" {
		_, _ = fmt.Fprintf(stderr, "soho queue: %s\n", problem)
		_, _ = fmt.Fprintf(stderr, "soho: %s\n", QueueUsage)
		return 2
	}
	dir := opts.Dir
	if dir == "" {
		d, err := DefaultDir(opts.env())
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "soho queue: %v\n", err)
			return 1
		}
		dir = d
	}
	rows, skipped := readWeights(dir)
	if jsonOut {
		return writeWeightsJSON(stdout, rows, skipped)
	}
	return writeWeightsText(stdout, rows, skipped)
}

func parseWeightsArgs(args []string) (jsonOut bool, problem string) {
	if len(args) == 0 {
		return false, "a subcommand is required"
	}
	if args[0] != "weights" {
		return false, fmt.Sprintf("unknown subcommand %q", args[0])
	}
	for _, arg := range args[1:] {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		return false, fmt.Sprintf("unknown argument %q", arg)
	}
	return jsonOut, ""
}

type weightRowOut struct {
	Repository    string  `json:"repository"`
	Label         string  `json:"label"`
	Runs          int     `json:"runs"`
	PeakBytes     int64   `json:"peak_bytes"`
	Cores         float64 `json:"cores"`
	LastWallMs    int64   `json:"last_wall_ms"`
	LongestWallMs int64   `json:"longest_wall_ms"`
	WeightMemory  int64   `json:"weight_memory_bytes"`
	WeightCores   float64 `json:"weight_cores"`
}

type weightsDocument struct {
	Schema  int            `json:"schema"`
	Weights []weightRowOut `json:"weights"`
	Skipped int            `json:"skipped"`
}

func writeWeightsJSON(stdout io.Writer, rows []weightSummary, skipped int) int {
	doc := weightsDocument{Schema: 1, Weights: make([]weightRowOut, 0, len(rows)), Skipped: skipped}
	for _, r := range rows {
		doc.Weights = append(doc.Weights, weightRowOut{
			Repository:    r.Repo,
			Label:         r.Label,
			Runs:          r.Runs,
			PeakBytes:     r.PeakBytes,
			Cores:         r.Cores,
			LastWallMs:    r.LastWallMs,
			LongestWallMs: r.LongestWallMs,
			WeightMemory:  r.WeightMemory,
			WeightCores:   r.WeightCores,
		})
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return 1
	}
	_, _ = stdout.Write(append(data, '\n'))
	return 0
}

func writeWeightsText(stdout io.Writer, rows []weightSummary, skipped int) int {
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "REPOSITORY\tLABEL\tRUNS\tPEAK\tCORES\tLAST\tLONGEST\tWEIGHT")
	for _, r := range rows {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%.1f\t%s\t%s\t%s, %.1f cores\n",
			sanitizeForLine(r.Repo), sanitizeForLine(r.Label), r.Runs,
			formatBytes(r.PeakBytes), r.Cores, formatWall(r.LastWallMs), formatWall(r.LongestWallMs),
			formatBytes(r.WeightMemory), r.WeightCores)
	}
	_ = w.Flush()
	if skipped > 0 {
		_, _ = fmt.Fprintf(stdout, "weights: skipped %d unreadable record(s)\n", skipped)
	}
	return 0
}
