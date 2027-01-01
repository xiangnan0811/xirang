package recovery

import (
	"context"
	"errors"
	"sync"
)

// The database fence remains authoritative across restarts. This gate joins
// the local SSH writer as well: changing a database row cannot interrupt a
// Write that the SFTP client has already issued.
type splitUploadKey struct {
	job, attempt, lease     string
	attemptFence, nodeFence uint64
}
type splitUpload struct {
	cancel    context.CancelFunc
	done      chan struct{}
	resolving chan struct{}
}

var splitUploads = struct {
	sync.Mutex
	active map[splitUploadKey]*splitUpload
}{active: make(map[splitUploadKey]*splitUpload)}
var errWaitSplitDrain = errors.New("split transfer still closing")

func beginSplitUpload(ctx context.Context, claim RecoveryWorkerClaim) (context.Context, func(), error) {
	key := splitUploadKey{claim.JobID, claim.AttemptID, claim.NodeLeaseID, claim.AttemptFence, claim.NodeFence}
	splitUploads.Lock()
	defer splitUploads.Unlock()
	if splitUploads.active[key] != nil {
		return nil, nil, ErrRecoveryWorkerFenceLost
	}
	child, cancel := context.WithCancel(ctx)
	upload := &splitUpload{cancel: cancel, done: make(chan struct{})}
	splitUploads.active[key] = upload
	return child, func() {
		cancel()
		splitUploads.Lock()
		close(upload.done)
		resolving := upload.resolving
		if resolving == nil {
			delete(splitUploads.active, key)
		}
		splitUploads.Unlock()
		// Do not race the worker's normal failure settlement against a cancel
		// already authorized while this upload was active.
		if resolving != nil {
			<-resolving
		}
	}, nil
}

// Called after requester, revision and attempt have been checked under lock.
// Roll back before joining: an upload may itself be waiting for its DB permit.
func stopSplitUpload(key splitUploadKey) (*splitUpload, error) {
	splitUploads.Lock()
	defer splitUploads.Unlock()
	upload := splitUploads.active[key]
	if upload == nil {
		return nil, nil
	}
	if upload.resolving != nil {
		return nil, ErrRecoveryWorkerFenceLost
	}
	upload.resolving = make(chan struct{})
	upload.cancel()
	return upload, errWaitSplitDrain
}

func finishSplitDrain(key splitUploadKey, u *splitUpload) {
	splitUploads.Lock()
	defer splitUploads.Unlock()
	close(u.resolving)
	u.resolving = nil
	select {
	case <-u.done:
		delete(splitUploads.active, key)
	default:
	}
}
