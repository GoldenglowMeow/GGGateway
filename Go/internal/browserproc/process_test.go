package browserproc

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Both subprocesses inherit the same stdout pipe. EOF is observable only
// after the browser stand-in and its descendant have both exited.
func TestProcessTree(t *testing.T) {
	const role = "GG_GATEWAY_TEST_CHILD"
	startHelper := func(value string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestProcessTree$")
		cmd.Env = append(os.Environ(), role+"="+value)
		return cmd
	}
	switch os.Getenv(role) {
	case "grandchild":
		if _, err := os.Stdout.Write([]byte("r")); err != nil {
			os.Exit(3)
		}
		time.Sleep(20 * time.Second)
		os.Exit(4)
	case "parent":
		child := startHelper("grandchild")
		child.Stdout = os.Stdout
		_ = child.Run()
		os.Exit(5)
	}
	profile := t.TempDir()
	if err := os.WriteFile(filepath.Join(profile, "test"), []byte("profile"), 0600); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := startHelper("parent")
	cmd.Stdout = w
	child, err := Start(cmd, profile)
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Stop(0)
	ready := make(chan error, 1)
	closed := make(chan error, 1)
	go func() {
		b := make([]byte, 1)
		_, err := io.ReadFull(r, b)
		if err == nil && b[0] != 'r' {
			err = errors.New("unexpected child output")
		}
		ready <- err
		_, err = io.Copy(io.Discard, r)
		closed <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("child did not start")
	}
	child.Stop(0)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("descendant kept pipe open")
	}
	if _, err = os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile still present: %v", err)
	}
}

func TestStartFailureCleansProfile(t *testing.T) {
	dir := t.TempDir()
	if _, err := Start(exec.Command(filepath.Join(dir, "missing-browser")), dir); err == nil {
		t.Fatal("expected start failure")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("profile left after failed start")
	}
}
