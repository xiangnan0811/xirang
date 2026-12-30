package runtime

import (
	"context"
	"crypto/sha256"
	"hash"
	"io"
	"sync"

	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
)

// This verifier observes only the reads admitted by the normal attempt broker.
// The HTTP input trailer is successful only after Close, so a mismatched final
// chunk never becomes available to the thumbnail decoder or the scanner.
type pngInput struct {
	content.AttemptInputSession
	gate         *pngPreviewGate
	job          *pngJob
	attempt      string
	mu           sync.Mutex
	digest       hash.Hash
	offset       int64
	busy, failed bool
}

func (g *pngPreviewGate) bindInput(jobID, attempt string, session content.AttemptInputSession) (content.AttemptInputSession, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	job := g.jobs[jobID]
	if job == nil {
		return nil, content.ErrAttemptSourceChanged
	}
	info := session.Info()
	if !g.runtime.now().Before(job.expires) || info.MediaType != "" || info.Size != job.source.Size || !info.Range {
		return nil, content.ErrAttemptSourceChanged
	}
	job.attempt = ""
	return &pngInput{AttemptInputSession: session, gate: g, job: job, attempt: attempt, digest: sha256.New()}, nil
}
func (p *pngInput) Info() content.AttemptSourceInfo {
	info := p.AttemptInputSession.Info()
	info.Sequential = false
	if p.job.capability == capabilityspec.CapabilityImageThumbnail {
		info.MediaType = "image/png"
	}
	return info
}
func (p *pngInput) OpenSequential(context.Context, int64) (content.AttemptReadHandle, error) {
	return nil, content.ErrAttemptSessionDenied
}
func (p *pngInput) OpenRange(ctx context.Context, offset, length int64) (content.AttemptReadHandle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed || p.busy || offset != p.offset || length <= 0 || length > p.job.source.Size-offset {
		return nil, content.ErrAttemptSessionDenied
	}
	read, err := p.AttemptInputSession.OpenRange(ctx, offset, length)
	if err != nil {
		return nil, err
	}
	p.busy = true
	return &pngRead{parent: p, inner: read, left: length, end: offset + length}, nil
}

type pngRead struct {
	parent    *pngInput
	inner     content.AttemptReadHandle
	left, end int64
	once      sync.Once
	err       error
}

func (r *pngRead) Read(b []byte) (int, error) {
	n, err := r.inner.Read(b)
	if n > 0 {
		_, _ = r.parent.digest.Write(b[:n])
		r.left -= int64(n)
	}
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}
func (r *pngRead) Close() error {
	r.once.Do(func() {
		p := r.parent
		err := r.inner.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.busy = false
		if err != nil || r.err != nil || r.left != 0 {
			p.failed = true
			r.err = content.ErrAttemptSourceChanged
			return
		}
		p.offset = r.end
		if p.offset != p.job.source.Size {
			return
		}
		g := p.gate
		g.mu.Lock()
		defer g.mu.Unlock()
		if [32]byte(p.digest.Sum(nil)) != p.job.source.Digest || g.jobs[p.job.id] != p.job || !g.runtime.now().Before(p.job.expires) {
			p.failed = true
			r.err = content.ErrAttemptSourceChanged
			return
		}
		p.job.attempt = p.attempt
	})
	return r.err
}
