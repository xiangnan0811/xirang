package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestBundledDefinitionsControlLifecycle(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	startup := &bundledWorkerStartup{control: writer, connected: true}
	fingerprint := strings.Repeat("a", 64)
	startup.ack(fingerprint)
	startup.setEnabled(true)
	startup.ack("invalid")
	startup.ack(fingerprint)
	startup.connectionClosed()
	startup.ack(fingerprint)
	startup.setEnabled(false)
	startup.setEnabled(true)
	startup.ack(fingerprint)
	startup.stop()
	startup.setEnabled(true)
	startup.close()
	payload, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	want := "enable\nack " + fingerprint + "\ndisable\n"
	if string(payload) != want {
		t.Fatalf("control = %q, want %q", payload, want)
	}
}
