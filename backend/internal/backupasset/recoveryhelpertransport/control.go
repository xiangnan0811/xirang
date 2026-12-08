package recoveryhelpertransport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"

	"xirang/backend/internal/backupasset/recoverytarget"
)

// MaxRequestBytes is the complete helper control frame ceiling, including the
// inventory. It is shared with the helper and admits inventories over 16 MiB.
const MaxRequestBytes = recoverytarget.MaxFrameBytes

// MaxResponseBytes bounds the complete helper response, including a describe
// result containing up to 128 service names of up to 255 bytes each.
const MaxResponseBytes = 64 << 10

// Request and Response are the helper's versioned protocol types. Run returns
// the exact response frame rather than re-encoding it.
type Request = recoverytarget.Request
type Response = recoverytarget.Response

// Frame is a bounded helper request prepared before staging or dispatch. Its
// bytes are private and each prepared frame can be dispatched at most once.
type Frame struct {
	payload []byte
	jobID   string
	used    *atomic.Bool
}

// Prepare serializes a typed request once, before any target mutation. Frames
// can then be passed to Stage and Run without copying their inventory.
func Prepare(request Request) (Frame, error) {
	// Reject inventories that cannot fit before the helper validator builds its
	// inventory index. Each item contributes at least its fields and object
	// punctuation to the eventual JSON frame.
	lowerBound := 0
	for _, item := range request.Items {
		for _, n := range []int{20, len(item.Path), len(item.Type), len(item.SHA256), len(item.LinkTarget)} {
			if n > MaxRequestBytes-lowerBound {
				return Frame{}, ErrNotStarted
			}
			lowerBound += n
		}
	}
	if !recoverytarget.ValidateRequest(request) {
		return Frame{}, ErrNotStarted
	}
	payload, err := requestFrame(request)
	if err != nil {
		return Frame{}, err
	}
	return Frame{payload: payload, jobID: request.JobID, used: new(atomic.Bool)}, nil
}

func requestFrame(request Request) ([]byte, error) {
	if request.Version != recoverytarget.SchemaVersion ||
		len(request.Operation) > 4096 || len(request.JobID) > 4096 ||
		len(request.Root) > 4096 || len(request.Parent) > 4096 || len(request.Name) > 4096 {
		return nil, ErrNotStarted
	}
	// Marshal the fixed part and each inventory item separately, enforcing the
	// complete limit as we go rather than marshaling an unbounded inventory.
	withoutItems := request
	withoutItems.Items = nil
	header, err := json.Marshal(withoutItems)
	if err != nil || len(header) > MaxRequestBytes {
		return nil, ErrNotStarted
	}
	if len(request.Items) == 0 {
		return header, nil
	}
	var frame bytes.Buffer
	_, _ = frame.Write(header[:len(header)-1])
	_, _ = frame.WriteString(`,"items":[`)
	for index, item := range request.Items {
		if len(item.Path) > 4096 || len(item.Type) > 4096 || len(item.SHA256) > 4096 || len(item.LinkTarget) > 4096 {
			return nil, ErrNotStarted
		}
		encoded, err := json.Marshal(item)
		overhead := 2
		if index != 0 {
			overhead++
		}
		if err != nil || len(encoded) > MaxRequestBytes-frame.Len()-overhead {
			return nil, ErrNotStarted
		}
		if index != 0 {
			_ = frame.WriteByte(',')
		}
		_, _ = frame.Write(encoded)
	}
	_, _ = frame.WriteString("]}")
	return frame.Bytes(), nil
}

func responseOutcome(frame []byte) (recoverytarget.Outcome, bool) {
	var response Response
	decoder := json.NewDecoder(bytes.NewReader(frame))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&response) != nil || response.Version != recoverytarget.SchemaVersion {
		return "", false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return "", false
	}
	switch response.Outcome {
	case recoverytarget.Ready, recoverytarget.Prepared, recoverytarget.Conflict, recoverytarget.Published, recoverytarget.SourceDrift,
		recoverytarget.Unavailable, recoverytarget.InvalidRequest, recoverytarget.Unknown:
		return response.Outcome, true
	default:
		return "", false
	}
}

// Run executes exactly one typed frame on the staged helper, returning its
// original bytes only after stdout closes and a successful real SSH exit. It
// accepts at most MaxResponseBytes, exactly one JSON value, schema version 1,
// known top-level fields and a known outcome. The caller must validate the
// operation-specific response shape; this decoder does not reject duplicate
// or case-folded JSON member names. No retries are performed. Any ambiguous
// helper attempt invalidates the Staged object and prevents cleanup, including
// when the caller cancels or times out.
// beforeStart, when supplied, runs after reobservation immediately before the
// SSH exec request; a rejection is reported as not started.
func (st *Staged) Run(ctx context.Context, frame Frame, beforeStart func(context.Context) error) ([]byte, error) {
	release, ok := st.guard(ctx)
	if !ok {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	defer release()
	if st.closed || st.unsafe {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	if len(frame.payload) == 0 || frame.used == nil || frame.jobID != st.jobID {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	stop := watchTransport(ctx, st.client)
	defer stop()
	if err := st.checkDirectories(ctx); err != nil {
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	id, err := st.observe(ctx, st.binary.name)
	if err != nil || !st.binary.id.sameFile(id) || !st.acceptFile(id) {
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	// Contents were read back and hashed during Stage. An unchanged device,
	// inode, ownership, mode, size and nanosecond modification/change times
	// establish that the verified bytes are still the same without repeatedly
	// transferring the whole helper on each run.
	if !frame.used.CompareAndSwap(false, true) {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	result := runFixedGuarded(ctx, st.client, shellQuote(st.binary.name)+" serve", frame.payload, MaxResponseBytes, maxProbeStderr, beforeStart)
	if !result.attempted {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	outcome, valid := responseOutcome(result.output)
	if result.err != nil || !result.exited || result.status != 0 || !valid {
		st.unsafe = true
		return nil, ErrUnknown
	}
	if outcome == recoverytarget.Unknown {
		st.unsafe = true
	}
	return result.output, nil
}

// Invalidate records that the caller could not establish the outcome from a
// response. It prevents further runs and makes Close retain the staged objects.
// Callers must finish response validation and invoke Invalidate before Close.
func (st *Staged) Invalidate() {
	if st == nil || st.gate == nil {
		return
	}
	<-st.gate
	st.unsafe = true
	st.gate <- struct{}{}
}

// Close finishes ownership of the dedicated SSH connection. It removes only
// the two recorded objects if every run completed and all identities still
// match. Unknown or canceled runs deliberately leave the remote objects alone.
func (st *Staged) Close(ctx context.Context) error {
	release, ok := st.guard(ctx)
	if !ok {
		return ErrUnavailable
	}
	defer release()
	if st.closed {
		return nil
	}
	st.closed = true
	stop := watchTransport(ctx, st.client)
	defer stop()
	var err error
	if st.unsafe {
		err = ErrUnknown
	} else if st.removeKnown(ctx, true) != nil {
		err = ErrUnavailable
	}
	if st.sftp.Close() != nil {
		err = errors.Join(err, ErrUnavailable)
	}
	if st.client.Close() != nil {
		err = errors.Join(err, ErrUnavailable)
	}
	return err
}
