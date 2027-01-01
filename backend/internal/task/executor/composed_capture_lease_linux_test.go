package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

// The first writer is really paused in the isolated command fixture. A pipe
// event from the second inspect synchronizes the interruption without polling.
func TestComposedWriterLeaseDuringStartup(t *testing.T) {
	for _, mode := range []string{"cancel", "disconnect", "expired", "rollback_failed", "inflight"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			name := "@xirang-pause-" + filepath.Base(filepath.Dir(root)) + "-" + mode + "-" + time.Now().Format("150405.000000000")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := listener.Close(); err != nil {
					t.Errorf("close listener: %v", err)
				}
			}()
			if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", root+":"+os.Getenv("PATH"))
			t.Setenv("WRITER_EVENTS", name)
			t.Setenv("WRITER_STATE", root)
			t.Setenv("WRITER_SCENARIO", mode)
			const script = `#!/usr/bin/env python3
import os,socket,sys,time
os.chdir(os.environ['WRITER_STATE'])
mode=os.environ['WRITER_SCENARIO']
op=sys.argv[3]
cid=sys.argv[-1]
def notify():
    s=socket.socket(socket.AF_UNIX)
    s.connect('\0'+os.environ['WRITER_EVENTS'][1:])
    s.close()
if op=='inspect':
    if cid[0]=='b' and mode!='inflight':
        notify()
        time.sleep(9)
    print(cid,'true','true' if os.path.exists(cid) else 'false','start')
elif op=='pause':
    with open('events','a') as f: f.write('+'+cid[0])
    if cid[0]=='b' and mode=='inflight':
        notify()
        time.sleep(.25)
    open(cid,'w').close()
elif op=='unpause':
    with open('events','a') as f: f.write('-'+cid[0])
    if mode=='rollback_failed': sys.exit(2)
    os.unlink(cid)
else: sys.exit(1)
`
			if err := os.WriteFile(filepath.Join(root, "docker"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ids := []string{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)}
			ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
			defer cancel()
			waitInspect := func() {
				t.Helper()
				c, err := listener.AcceptUnix()
				if err != nil {
					t.Fatal(err)
				}
				_ = c.Close()
				if _, err := os.Stat(filepath.Join(root, ids[0])); err != nil {
					t.Fatal("first writer not paused before blocking second")
				}
			}
			if mode == "cancel" || mode == "rollback_failed" || mode == "inflight" {
				done := make(chan error, 1)
				go func() {
					release, err := pauseComposedWriters(ctx, model.Node{}, ids)
					if release != nil {
						err = errors.Join(err, release())
					}
					done <- err
				}()
				waitInspect()
				cancel()
				select {
				case err := <-done:
					var unknown *RemoteExecutionUnknownError
					if !errors.Is(err, context.Canceled) || errors.Is(err, ErrWriterRestorationUnknown) != (mode == "rollback_failed") || errors.As(err, &unknown) != (mode == "rollback_failed") {
						t.Fatalf("incorrect cleanup classification: %v", err)
					}
				case <-time.After(4 * time.Second):
					t.Fatal("cancellation waited for a blocked inspection")
				}
			} else {
				cmd, cleanup, err := composedPython(ctx, model.Node{}, composedWriterSupervisor)
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				in, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := in.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
						t.Errorf("close supervisor input: %v", err)
					}
				}()
				out, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err = cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if err = json.NewEncoder(in).Encode(ids); err != nil {
					t.Fatal(err)
				}
				waitInspect()
				start := time.Now()
				if mode == "disconnect" {
					if _, err = in.Write([]byte("....")); err != nil {
						t.Fatal(err)
					}
					if err := in.Close(); err != nil {
						t.Fatal(err)
					}
				}
				status, err := io.ReadAll(out)
				waitErr := cmd.Wait()
				if err != nil || waitErr == nil || string(status) != "E" || cmd.ProcessState.ExitCode() != 76 || time.Since(start) > 7*time.Second {
					t.Fatalf("startup lease not aborted promptly: %q, %v", status, waitErr)
				}
			}
			events, err := os.ReadFile(filepath.Join(root, "events"))
			want := "+a-a"
			if mode == "inflight" {
				want = "+a+b-b-a"
			}
			if err != nil || string(events) != want {
				t.Fatalf("unexpected pause sequence %q", events)
			}
			for i, id := range ids {
				_, err := os.Stat(filepath.Join(root, id))
				if (err == nil) != (i == 0 && mode == "rollback_failed") {
					t.Fatalf("incorrect restoration for writer %d", i)
				}
			}
		})
	}
}
