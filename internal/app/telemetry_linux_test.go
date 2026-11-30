package app

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestTelemetryJournalSocket(t *testing.T) {
	const child = "RELAY_TEST_JOURNAL_SOCKET"
	if os.Getenv(child) == "1" {
		tel, err := newTelemetry(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		tel.log("started", "")
		// The parent acknowledges the record before we stop the asynchronous writer.
		if _, err := bufio.NewReader(os.Stdin).ReadByte(); err != nil {
			t.Fatal(err)
		}
		if err := tel.close(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}

	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader := os.NewFile(uintptr(pair[0]), "journal")
	defer func() { _ = reader.Close() }()
	writer := os.NewFile(uintptr(pair[1]), "stderr")
	defer func() { _ = writer.Close() }()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTelemetryJournalSocket$")
	cmd.Env = append(os.Environ(), child+"=1")
	cmd.Stdout = os.Stdout
	cmd.Stderr = writer
	ack, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ack.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var record struct{ Msg string }
	if err := json.NewDecoder(reader).Decode(&record); err != nil || record.Msg != "started" {
		t.Fatalf("journal record = %q, error = %v", record.Msg, err)
	}
	if _, err := ack.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
