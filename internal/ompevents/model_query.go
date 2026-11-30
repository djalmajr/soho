package ompevents

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	ModelRequestFile = "model-request.json"
	ModelReceiptFile = "model-receipt.json"
	modelQueryLimit  = time.Second
	modelRecordLimit = 1024
)

var selectedModelPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}/[A-Za-z0-9._:/-]{1,128}$`)

type modelRequest struct {
	Version    int    `json:"v"`
	Generation string `json:"generation"`
	Terminal   string `json:"terminal"`
	Session    string `json:"session"`
	PID        int64  `json:"pid"`
	ID         string `json:"request_id"`
	DeadlineMS int64  `json:"deadline_ms"`
}

// ModelObservation is a sample taken in response to one exact query of the
// managed session. It is valid at the time of the answer. An unsupported model
// reports no effective effort and no levels.
type ModelObservation struct {
	Model     string
	Thinking  string
	Effective string
	Levels    []string
}

// QueryModel asks the managed extension for a passive sample without typing
// into OMP. A concurrent, unavailable or changed launch gives no observation.
func QueryModel(ctx context.Context, stateDir, name string, expected DecisionExpectation) (ModelObservation, bool) {
	ctx, cancel := context.WithTimeout(ctx, modelQueryLimit)
	defer cancel()
	binding, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || binding.Generation != expected.Generation || binding.Terminal != expected.Terminal ||
		!transportTerminal(expected.Terminal) || !validDecisionText(expected.Session) || expected.PID <= 0 {
		return ModelObservation{}, false
	}
	dir := filepath.Dir(binding.EventFile)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModePerm != 0o700 {
		return ModelObservation{}, false
	}
	id, err := NewShutdownRequestID()
	if err != nil {
		return ModelObservation{}, false
	}
	deadline, _ := ctx.Deadline()
	request := modelRequest{Version: 1, Generation: expected.Generation, Terminal: expected.Terminal,
		Session: expected.Session, PID: expected.PID, ID: id, DeadlineMS: deadline.UnixMilli()}
	requestPath := filepath.Join(dir, ModelRequestFile)
	owned, ok := publishModelRequest(requestPath, request)
	if !ok {
		return ModelObservation{}, false
	}
	defer removeModelRequest(requestPath, owned, info)

	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	receiptPath := filepath.Join(dir, ModelReceiptFile)
	for ctx.Err() == nil {
		current, err := os.Lstat(dir)
		if err != nil || !os.SameFile(info, current) {
			break
		}
		if result, ok := readModelReceipt(receiptPath, request); ok {
			latest, present := ReadLaunchState(ctx, stateDir, name)
			currentRequest, err := os.Lstat(requestPath)
			if present && latest == binding && err == nil && os.SameFile(owned, currentRequest) {
				return result, true
			}
			break
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return ModelObservation{}, false
}

func publishModelRequest(path string, req modelRequest) (os.FileInfo, bool) {
	body, err := json.Marshal(req)
	if err != nil || len(body) >= modelRecordLimit {
		return nil, false
	}
	tmp := path + ".tmp-" + req.ID
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, false
	}
	defer os.Remove(tmp)
	info, statErr := file.Stat()
	_, writeErr := file.Write(append(body, '\n'))
	closeErr := file.Close()
	// Exclusive publication avoids overwriting a concurrent reader's query.
	if statErr != nil || writeErr != nil || closeErr != nil || os.Link(tmp, path) != nil {
		return nil, false
	}
	return info, true
}

func removeModelRequest(path string, owned, dirInfo os.FileInfo) {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !os.SameFile(dirInfo, dir) {
		return
	}
	current, err := os.Lstat(path)
	if err == nil && os.SameFile(owned, current) {
		_ = os.Remove(path)
	}
}

func readModelReceipt(path string, req modelRequest) (ModelObservation, bool) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > modelRecordLimit {
		return ModelObservation{}, false
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return ModelObservation{}, false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || opened.Size() != before.Size() {
		return ModelObservation{}, false
	}
	body, err := io.ReadAll(io.LimitReader(file, modelRecordLimit+1))
	if err != nil || int64(len(body)) != before.Size() || body[len(body)-1] != '\n' {
		return ModelObservation{}, false
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) || after.Size() != opened.Size() {
		return ModelObservation{}, false
	}
	return parseModelReceipt(body, req)
}

func parseModelReceipt(body []byte, req modelRequest) (ModelObservation, bool) {
	var fields map[string]json.RawMessage
	if len(body) > modelRecordLimit || !decisionKeysUnique(body) || json.Unmarshal(body, &fields) != nil {
		return ModelObservation{}, false
	}
	var (
		identity modelRequest
		result   ModelObservation
	)
	if !decisionField(fields, "v", &identity.Version) || identity.Version != req.Version ||
		!decisionField(fields, "generation", &identity.Generation) || identity.Generation != req.Generation ||
		!decisionField(fields, "terminal", &identity.Terminal) || identity.Terminal != req.Terminal ||
		!decisionField(fields, "session", &identity.Session) || identity.Session != req.Session ||
		!decisionField(fields, "pid", &identity.PID) || identity.PID != req.PID ||
		!decisionField(fields, "request_id", &identity.ID) || identity.ID != req.ID ||
		!decisionField(fields, "model", &result.Model) || !selectedModelPattern.MatchString(result.Model) ||
		!decisionField(fields, "thinking", &result.Thinking) {
		return ModelObservation{}, false
	}
	switch result.Thinking {
	case "unsupported":
		if len(fields) != 9 || !bytes.Equal(fields["effective"], []byte("null")) {
			return ModelObservation{}, false
		}
	case "reported":
		if len(fields) != 10 || !decisionField(fields, "levels", &result.Levels) ||
			len(result.Levels) == 0 || len(result.Levels) > 7 || !decisionField(fields, "effective", &result.Effective) {
			return ModelObservation{}, false
		}
		seen := make(map[string]bool, len(result.Levels))
		for _, level := range result.Levels {
			switch level {
			case "off", "minimal", "low", "medium", "high", "xhigh", "max":
			default:
				return ModelObservation{}, false
			}
			if seen[level] {
				return ModelObservation{}, false
			}
			seen[level] = true
		}
		if result.Effective != "off" && !slices.Contains(result.Levels, result.Effective) {
			return ModelObservation{}, false
		}
	default:
		return ModelObservation{}, false
	}
	return result, true
}
