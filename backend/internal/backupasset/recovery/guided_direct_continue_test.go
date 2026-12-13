package recovery

import (
	"errors"
	"fmt"
	"io"
	"testing"
)

type guidedDirectContinueWriter struct {
	write func([]byte) (int, error)
	close func() error
}

func (writer guidedDirectContinueWriter) Write(data []byte) (int, error) {
	return writer.write(data)
}

func (writer guidedDirectContinueWriter) Close() error {
	return writer.close()
}

func TestGuidedDirectContinueCloseErrors(t *testing.T) {
	writeErr := errors.New("write failed")
	closeErr := errors.New("close failed")
	wrappedEOF := fmt.Errorf("close: %w", io.EOF)
	tests := []struct {
		name       string
		n          int
		writeErr   error
		closeErr   error
		want       error
		wantClosed bool
	}{
		{"completed and closed", 9, nil, nil, nil, true},
		{"completed and peer closed", 9, nil, io.EOF, nil, true},
		{"completed and close failed", 9, nil, closeErr, closeErr, true},
		{"completed and wrapped EOF", 9, nil, wrappedEOF, wrappedEOF, true},
		{"write EOF", 0, io.EOF, io.EOF, io.EOF, false},
		{"partial write failure", 1, writeErr, io.EOF, writeErr, false},
		{"short write", 1, nil, io.EOF, io.ErrShortWrite, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			closed := false
			writer := guidedDirectContinueWriter{
				write: func(data []byte) (int, error) {
					if string(data) != "continue\n" {
						t.Fatalf("unexpected input %q", data)
					}
					return tc.n, tc.writeErr
				},
				close: func() error { closed = true; return tc.closeErr },
			}
			if got := continueGuidedDirectObservation(writer); got != tc.want {
				t.Fatalf("error = %v, want %v", got, tc.want)
			}
			if closed != tc.wantClosed {
				t.Fatalf("closed = %v, want %v", closed, tc.wantClosed)
			}
		})
	}
}
