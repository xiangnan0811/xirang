package recoverytarget

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"
)

type pgDelete struct{}

// The helper only talks to the local Engine. No CLI, shell, environment from
// the host, or Docker endpoint supplied by the archive is involved.
func pgRequest(ctx context.Context, route string, body any, upgrade bool) (net.Conn, *bufio.Reader, *http.Response, func(), error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, nil, nil, nil, errPG
	}
	method := http.MethodPost
	if body == nil {
		method = http.MethodGet
		data = nil
	} else if _, remove := body.(pgDelete); remove {
		method = http.MethodDelete
		data = nil
	} else if _, empty := body.(struct{}); empty {
		data = nil
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker/v1.44"+route, bytes.NewReader(data))
	if err != nil {
		return nil, nil, nil, nil, errPG
	}
	req.Header.Set("Content-Type", "application/json")
	if upgrade {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "tcp")
	} else {
		req.Close = true
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", "/var/run/docker.sock")
	if err != nil {
		return nil, nil, nil, nil, errPG
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	closeConn := func() { stop(); _ = conn.Close() }
	reader := bufio.NewReader(conn)
	if req.Write(conn) == nil {
		if resp, e := http.ReadResponse(reader, req); e == nil {
			return conn, reader, resp, closeConn, nil
		}
	}
	closeConn()
	return nil, nil, nil, nil, errPG
}

func pgAPI(ctx context.Context, route string, body any, status int, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, _, r, closeConn, err := pgRequest(ctx, route, body, false)
	if err != nil {
		return err
	}
	defer closeConn()
	defer func() { _ = r.Body.Close() }()
	if r.StatusCode != status {
		return errPG
	}
	if out != nil {
		data, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(data) > 1<<20 || json.Unmarshal(data, out) != nil {
			return errPG
		}
	}
	return nil
}

func pgStreams(in io.Reader, out io.Writer) error {
	var header [8]byte
	for {
		if _, err := io.ReadFull(in, header[:]); err == io.EOF {
			return nil
		} else if err != nil {
			return errPG
		}
		dest := io.Discard
		switch header[0] {
		case 1:
			dest = out
		case 2:
		default:
			return errPG
		}
		length := int64(binary.BigEndian.Uint32(header[4:]))
		if bounded, ok := dest.(*pgOutput); ok && length > int64(bounded.limit-bounded.Len()) {
			return errPG
		}
		if _, err := io.CopyN(dest, in, length); err != nil {
			return errPG
		}
	}
}

// Attach before sending any data, drain stdout and stderr concurrently with
// input, then require a terminal exit status. Never surface tool diagnostics.
func (s *pgServer) exec(ctx context.Context, args, env []string, in io.Reader, out io.Writer) error {
	var exec struct{ ID string }
	body := map[string]any{"User": "postgres", "Cmd": args, "Env": env, "AttachStdin": in != nil, "AttachStdout": true, "AttachStderr": true}
	if pgAPI(ctx, "/containers/"+s.id+"/exec", body, http.StatusCreated, &exec) != nil || !lowerHex(exec.ID, 64) {
		return errPG
	}
	route := "/exec/" + exec.ID
	conn, reader, resp, closeConn, err := pgRequest(ctx, route+"/start", struct{ Detach bool }{}, true)
	if err != nil {
		return err
	}
	defer closeConn()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return errPG
	}
	sent := make(chan error, 1)
	go func() {
		var e error
		if in != nil {
			_, e = io.Copy(conn, in)
		}
		if e == nil {
			e = conn.(*net.UnixConn).CloseWrite()
		}
		if e != nil {
			_ = conn.Close()
		}
		sent <- e
	}()
	err = pgStreams(reader, out)
	if err != nil {
		_ = conn.Close()
	}
	if sendErr := <-sent; err != nil || sendErr != nil {
		return errPG
	}
	var state struct {
		Running     *bool
		ExitCode    *int
		ContainerID string
	}
	if pgAPI(ctx, route+"/json", nil, http.StatusOK, &state) != nil || state.ContainerID != s.id || state.Running == nil || *state.Running || state.ExitCode == nil || *state.ExitCode != 0 {
		return errPG
	}
	return nil
}
