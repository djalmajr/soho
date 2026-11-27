package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/transcript"
	"github.com/djalmajr/soho/internal/transport"
)

// loadOMPEventLaunch reads the private binding with the strict bounded reader.
func loadOMPEventLaunch(sd, agent string) (ompevents.LaunchState, bool) {
	return ompevents.ReadLaunchState(context.Background(), sd, agent)
}

// ompEventBinding carries the one binding resolution and the live identity an
// event proof is pinned to. Resolving once prevents a replaced binding from
// being read differently by the expectation and the proof.
type ompEventBinding struct {
	state    ompevents.LaunchState
	exp      ompevents.Expectation
	identity ompDispatchIdentity
	source   string
}

// ompeventExpectationCtx binds evidence to the live pane, the announced Herdr
// OMP journal session and the private launch binding from one bounded read.
// A changed workspace, pane, terminal, session source or generation cannot
// inherit evidence from the worker that was there before.
func ompeventExpectationCtx(svc transport.Services, sd, agent, pane string, ctx context.Context, call transport.Call) (ompEventBinding, bool) {
	var b ompEventBinding
	state, ok := ompevents.ReadLaunchState(ctx, sd, agent)
	if !ok {
		return b, false
	}
	identity, source := readOMPIdentityCtx(svc, pane, ctx, call)
	session := ompevents.SessionFromJournal(identity.Session.Path)
	if identity.Name != agent || identity.Kind != "omp" || identity.Pane != pane ||
		identity.Workspace != filepath.Base(sd) || identity.Terminal == "" ||
		identity.Session.Kind != "path" || session == "" || source != "herdr:omp" {
		return b, false
	}
	return ompEventBinding{
		state:    state,
		identity: identity,
		source:   source,
		exp: ompevents.Expectation{
			Name:       agent,
			Pane:       pane,
			Terminal:   identity.Terminal,
			Session:    session,
			Generation: state.Generation,
		},
	}, true
}

func ompeventExpectation(svc transport.Services, sd, agent, pane string, ceiling *dispatchWaitBudget) (ompEventBinding, bool) {
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return ompEventBinding{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	return ompeventExpectationCtx(svc, sd, agent, pane, ctx, call)
}

// armOMPEventArrival pins the pre-send roster row, live identity and event-file
// baseline before a cold OMP brief is sent. digest must be the SHA-256 of the
// exact text handed to Runtime.Send, not of the brief path. The proof accepts
// only an input with that digest in the pinned generation and a completed
// native turn, then rechecks the live identity and roster row inside the same
// deadline before it can confirm arrival.
func armOMPEventArrival(svc transport.Services, sd, agent, pane, row, text string, ceiling *dispatchWaitBudget) func() bool {
	b, ok := ompeventExpectation(svc, sd, agent, pane, ceiling)
	if !ok {
		return nil
	}
	sum := sha256.Sum256([]byte(text))
	digest := hex.EncodeToString(sum[:])
	return armOMPEventProof(b.exp, b.state.EventFile, digest, ceiling, func(ctx context.Context, call transport.Call) bool {
		current, source := readOMPIdentityCtx(svc, pane, ctx, call)
		return current == b.identity && source == b.source && core.RosterLine(sd, agent) == row
	})
}

// armOMPEventProof is the service-free core of the arrival proof. verify runs
// after positive event evidence, under the same bounded observation call, and
// must hold for the receipt to be used.
func armOMPEventProof(exp ompevents.Expectation, eventFile, digest string, ceiling *dispatchWaitBudget, verify func(context.Context, transport.Call) bool) func() bool {
	if _, ok := dispatchObservationCall(ceiling); !ok {
		return nil
	}
	file, ok := ompevents.Open(context.Background(), eventFile, filepath.Dir(eventFile))
	if !ok {
		return nil
	}
	probed := false
	return func() bool {
		if probed {
			return false
		}
		call, ok := dispatchObservationCall(ceiling)
		if !ok {
			return false
		}
		readCtx, readCancel := context.WithTimeout(context.Background(), call.Timeout)
		defer readCancel()
		records, ok := file.Read(readCtx, nil)
		if !ok {
			return false
		}
		if ompevents.EvaluateInput(records, exp, digest, 0).Decision != ompevents.Accept {
			return false
		}
		if verify != nil && !verify(readCtx, call) {
			return false
		}
		probed = true
		return true
	}
}

// ompCompactArm pins the event file and the pinned journal offset before a
// manual /compact is sent. Both baselines are taken before the command, so an
// event or journal compaction record seen afterwards belongs to this attempt.
type ompCompactArm struct {
	svc         transport.Services
	sd, agent   string
	pane        string
	exp         ompevents.Expectation
	identity    ompDispatchIdentity
	source      string
	eventFile   ompevents.File
	journalPath string
	journalOff  int64
}

func armOMPCompact(svc transport.Services, sd, agent, pane string, ctx context.Context, call transport.Call) (*ompCompactArm, bool) {
	b, ok := ompeventExpectationCtx(svc, sd, agent, pane, ctx, call)
	if !ok {
		return nil, false
	}
	file, ok := ompevents.Open(ctx, b.state.EventFile, filepath.Dir(b.state.EventFile))
	if !ok {
		return nil, false
	}
	// The announced OMP journal is the same path the identity read reports;
	// the Claude transcript resolver builds a different, kind=id path and is
	// not used here.
	journalPath := b.identity.Session.Path
	if !filepath.IsAbs(journalPath) || ompevents.SessionFromJournal(journalPath) != b.exp.Session {
		return nil, false
	}
	info, err := os.Lstat(journalPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return &ompCompactArm{
		svc: svc, sd: sd, agent: agent, pane: pane, exp: b.exp, identity: b.identity, source: b.source,
		eventFile: file, journalPath: journalPath, journalOff: info.Size(),
	}, true
}

// proved requires exactly one new manual compaction in the journal, a matching
// native event in the same generation after the pinned baseline, and the same
// live identity that was pinned before the command. No timestamp alone can
// admit the proof.
func (a *ompCompactArm) proved(ctx context.Context, call transport.Call) bool {
	ids, ok := transcript.OMPNewCompactions(ctx, a.journalPath, a.journalOff)
	if !ok || len(ids) != 1 {
		return false
	}
	records, ok := a.eventFile.Read(ctx, nil)
	if !ok {
		return false
	}
	res := ompevents.EvaluateCompactNew(records, a.exp, ids[0])
	if res.Decision != ompevents.Accept {
		return false
	}
	current, source := readOMPIdentityCtx(a.svc, a.pane, ctx, call)
	return current == a.identity && source == a.source
}

// ompEventCompactProof checks native compact evidence against a pinned event
// baseline using an explicit journal compaction ID and attempt window. It is
// kept for callers that already own the journal ID; public compact uses the
// exactly-new arm above.
func ompEventCompactProof(sd, agent string, exp ompevents.Expectation, journalID string, afterTS, beforeTS int64, ceiling *dispatchWaitBudget) (bool, string) {
	state, ok := loadOMPEventLaunch(sd, agent)
	if !ok || state.Generation != exp.Generation {
		return false, "no launch binding"
	}
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return false, "no observation budget"
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	records, ok := ompevents.ReadAll(ctx, state.EventFile, filepath.Join(sd, "omp-events"))
	if !ok {
		return false, "event file unreadable or redirected"
	}
	res := ompevents.EvaluateCompact(records, exp, journalID, afterTS, beforeTS)
	if res.Decision != ompevents.Accept {
		return false, res.Reason
	}
	return true, res.Reason
}
