package browserproc

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Run as a real Windows job. The launcher passes stdout to a second process,
// then exits. That process must still be alive when the controller attaches.
func TestBrowserLauncherHandoff(t *testing.T) {
	const key = "GG_BROWSERPROC_ROLE"
	makeCmd := func(role string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestBrowserLauncherHandoff$")
		cmd.Env = append(os.Environ(), key+"="+role)
		return cmd
	}
	switch os.Getenv(key) {
	case "successor":
		if _, err := os.Stdout.Write([]byte("!")); err != nil {
			os.Exit(8)
		}
		time.Sleep(30 * time.Second)
		os.Exit(9)
	case "launcher", "failed":
		cmd := makeCmd("successor")
		cmd.Stdout = os.Stdout
		if cmd.Start() != nil {
			os.Exit(10)
		}
		if os.Getenv(key) == "failed" {
			os.Exit(7)
		}
		os.Exit(0)
	}
	for _, tc := range []struct {
		name, role             string
		signing, connect, keep bool
	}{
		{"signing", "launcher", true, true, true},
		{"cancel-before-ready", "launcher", true, false, true},
		{"launcher-error", "failed", true, false, false},
		{"login-helper", "launcher", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "profile")
			if err := os.WriteFile(marker, []byte("profile"), 0600); err != nil {
				t.Fatal(err)
			}
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			cmd := makeCmd(tc.role)
			cmd.Stdout = w
			startProcess := Start
			if tc.signing {
				startProcess = StartBrowser
			}
			child, err := startProcess(cmd, dir)
			w.Close()
			if err != nil {
				t.Fatal(err)
			}
			defer child.Stop(0)
			ready := make(chan error, 1)
			eof := make(chan error, 1)
			go func() {
				var ping [1]byte
				_, err := io.ReadFull(r, ping[:])
				ready <- err
				_, err = io.Copy(io.Discard, r)
				eof <- err
			}()
			if tc.keep {
				select {
				case err := <-ready:
					if err != nil {
						t.Fatal("child did not start", err)
					}
				case <-time.After(8 * time.Second):
					t.Fatal("child did not signal")
				}
				select {
				case <-child.Done():
					t.Fatal("the launcher exit killed the successor")
				case <-time.After(1200 * time.Millisecond):
				}
				if child.LauncherStatus() != JobHasChildren {
					t.Fatal("missing handoff", child.LauncherStatus())
				}
				if _, err := os.Stat(marker); err != nil {
					t.Fatal("profile was removed during handoff", err)
				}
				if tc.connect {
					child.Connected()
				}
				child.Stop(0)
			}
			select {
			case <-child.Done():
			case <-time.After(6 * time.Second):
				t.Fatal("job did not terminate")
			}
			select {
			case err := <-eof:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("successor still holds inherited pipe")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("temporary profile still exists", err)
			}
		})
	}
}
