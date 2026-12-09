//go:build !linux

package processing

import (
	"net"
	"os"
)

func NewBundledWorkerSocketpair() (core, worker *os.File, err error) {
	return nil, nil, ErrWorkerTransportUnsupported
}

func AcceptBundledWorkerConn(file *os.File) (net.Conn, error) {
	if file != nil {
		_ = file.Close()
	}
	return nil, ErrWorkerTransportUnsupported
}
