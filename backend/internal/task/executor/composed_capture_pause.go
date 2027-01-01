package executor

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
)

// The reader owns the pause, including rollback when the Core process or SSH
// transport disappears. Only successful transitions are ours to reverse.
const composedWriterSupervisor = `import json,os,select,signal,subprocess,sys,time
stopping=False
released=False
restored=True
owned=[]
def stop(sig,frame):
    global stopping
    stopping=True
for sig in (signal.SIGHUP,signal.SIGTERM,signal.SIGINT): signal.signal(sig,stop)
line=open(0,'rb',buffering=0,closefd=False).readline(16384)
if not line:
    os.write(1,b'E')
    sys.exit(76)
ids=json.loads(line)
deadline=time.monotonic()+5
def lease(wait=0):
    global stopping,released,deadline
    if stopping: return False
    # An expired lease cannot be renewed by buffered heartbeats. Consume all
    # pending bytes before dispatch so an R or EOF takes priority over dots.
    while True:
        remaining=deadline-time.monotonic()
        if remaining<=0 or stopping: break
        if not select.select([0],[],[],min(wait,remaining))[0]:
            if time.monotonic()<deadline and not stopping: return True
            break
        data=os.read(0,4096)
        if not data or time.monotonic()>=deadline: break
        control=data.lstrip(b'.')
        if control:
            released=control==b'R'
            break
        deadline=time.monotonic()+5
        wait=0
    stopping=True
    return False

def docker(*args,rollback=False):
    if not rollback and not lease(): raise InterruptedError()
    cmd=['docker','--host','unix:///var/run/docker.sock',*args]
    with subprocess.Popen(cmd,stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL) as child:
        end=time.monotonic()+10
        try:
            while True:
                left=end-time.monotonic()
                if left<=0: raise subprocess.TimeoutExpired(cmd,10)
                try:
                    out,_=child.communicate(timeout=left if rollback else min(.05,left))
                    break
                except subprocess.TimeoutExpired:
                    # Never abandon a pause that Docker may already be applying.
                    if not rollback and not lease() and args[0]=='inspect': raise InterruptedError()
            if child.returncode: raise subprocess.CalledProcessError(child.returncode,cmd)
            return out.strip()
        finally:
            if child.poll() is None: child.kill()

def state(cid,rollback=False):
    return docker('inspect','--type','container','--format','{{.Id}} {{.State.Running}} {{.State.Paused}} {{.State.StartedAt}}',cid,rollback=rollback).decode().split()
started=False
try:
    for cid in ids:
        ident,running,paused,start=state(cid)
        if ident!=cid or running!='true' or paused!='false': raise ValueError()
        try:
            docker('pause',cid)
        except (subprocess.SubprocessError,OSError) as e:
            # Without a successful pause acknowledgement, a competing holder
            # may own the pause. Do not release it on that holder's behalf.
            if not isinstance(e,InterruptedError): restored=False
            raise
        owned.append((cid,start))
        if state(cid)!=[cid,'true','true',start]: raise ValueError()
    if lease():
        os.write(1,b'P')
        started=True
        while lease(5): pass
except Exception: pass
finally:
    for cid,start in reversed(owned):
        try:
            current=state(cid,True)
            if current==[cid,'true','false',start]: continue
            if current!=[cid,'true','true',start]:
                restored=False
                continue
            try: docker('unpause',cid,rollback=True)
            except subprocess.SubprocessError: pass
            if state(cid,True)!=[cid,'true','false',start]: restored=False
        except Exception: restored=False
if restored and released and started: os.write(1,b'R')
else:
    os.write(1,b'E' if restored else b'U')
    sys.exit(76)
`

// ErrWriterRestorationUnknown retains the no-retry semantics of an ambiguous
// remote action while identifying the resource that still needs attention.
var ErrWriterRestorationUnknown = errors.New("application writer restoration unconfirmed")

func pauseComposedWriters(ctx context.Context, node model.Node, ids []string) (func() error, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 || len(ids) > 128 {
		return nil, errors.New("application writers unavailable")
	}
	for _, id := range ids {
		if _, err := hex.DecodeString(id); len(id) != 64 || err != nil {
			return nil, errors.New("application writer identity invalid")
		}
	}
	// Cancellation closes the lease, never kill the owner while it is thawing.
	owner, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd, cleanup, err := composedPython(owner, node, composedWriterSupervisor)
	if err != nil {
		cancel()
		return nil, errors.New("application writer supervisor unavailable")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		cleanup()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		cleanup()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		cleanup()
		return nil, errors.New("application writer supervisor unavailable")
	}
	confirmed := make(chan error, 1)
	ready := make(chan struct{}, 1)
	go func() {
		var signal [1]byte
		_, readErr := io.ReadFull(stdout, signal[:])
		if readErr == nil && signal[0] == 'P' {
			ready <- struct{}{}
			_, readErr = io.ReadFull(stdout, signal[:])
		}
		waitErr := cmd.Wait()
		if readErr == nil && signal[0] == 'E' && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 76 {
			confirmed <- errors.New("application pause interrupted; previous state restored")
			return
		}
		if waitErr != nil || readErr != nil || signal[0] != 'R' {
			confirmed <- markRemoteExecutionUnknown(ErrWriterRestorationUnknown)
			return
		}
		confirmed <- nil
	}()
	stop := make(chan struct{})
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		defer func() {
			if err := stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
				logger.Module("executor").Warn().Msg("关闭应用停写监督进程输入管道失败")
			}
		}()
		if ctx.Err() != nil || json.NewEncoder(stdin).Encode(ids) != nil {
			return
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_, _ = stdin.Write([]byte{'R'})
				return
			case <-ticker.C:
				if ctx.Err() != nil {
					continue
				}
				if _, err := stdin.Write([]byte{'.'}); err != nil {
					return
				}
			case <-stop:
				_, _ = stdin.Write([]byte{'R'})
				return
			}
		}
	}()
	release := sync.OnceValue(func() error {
		defer cleanup()
		defer cancel()
		close(stop)
		timer := time.NewTimer((15 + 30*time.Duration(len(ids))) * time.Second)
		defer timer.Stop()
		select {
		case err := <-confirmed:
			<-inputDone
			return err
		case <-timer.C:
			// A disconnected SSH client can be closed. The remote lease owner must
			// still run its finally block. Never kill a local owner during cleanup.
			if strings.TrimSpace(node.Host) != "" {
				cancel()
			}
			<-inputDone
			return <-confirmed
		}
	})
	select {
	case <-ready:
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), release())
		}
		return release, nil
	case err := <-confirmed:
		close(stop)
		<-inputDone
		cancel()
		cleanup()
		return nil, errors.Join(ctx.Err(), errors.New("application writers could not be paused"), err)
	case <-ctx.Done():
		return nil, errors.Join(ctx.Err(), release())
	}
}
