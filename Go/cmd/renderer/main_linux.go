// Command renderer runs only inside the disposable, networkless Compose
// service. It has no access to the gateway database, secrets or the host.
package main

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browserproc"
)

func main() {
	if os.Geteuid() == 0 {
		log.Fatal("renderer requires an unprivileged user")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		log.Fatal(err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback == 0 {
			log.Fatal("renderer requires network_mode: none")
		}
	}
	if _, err = os.Stat("/.dockerenv"); err != nil {
		if _, err = os.Stat("/run/.containerenv"); err != nil {
			log.Fatal("renderer requires a container")
		}
	}
	const socket = "/ipc/renderer.sock"
	if err = os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		log.Fatal(err)
	}
	if err = os.Chmod(socket, 0600); err != nil {
		log.Fatal(err)
	}
	for {
		c, e := ln.Accept()
		if e != nil {
			log.Fatal(e)
		}
		serve(c)
	}
}
func serve(c net.Conn) {
	defer c.Close()
	in, write, err := os.Pipe()
	if err != nil {
		return
	}
	defer write.Close()
	read, out, err := os.Pipe()
	if err != nil {
		in.Close()
		return
	}
	defer read.Close()
	dir, err := os.MkdirTemp("", "gg-")
	if err != nil {
		in.Close()
		out.Close()
		log.Print(err)
		return
	}
	// Chrome's namespace sandbox isn't available under Docker's default
	// seccomp profile. Isolation is provided by this separate restricted container.
	cmd := exec.Command("chromium-headless-shell", "--no-sandbox", "--disable-gpu", "--disable-blink-features=AutomationControlled", "--disable-background-networking", "--disable-dev-shm-usage", "--remote-debugging-pipe", "--user-data-dir="+filepath.Join(dir, "profile"), "about:blank")
	cmd.ExtraFiles = []*os.File{in, out}
	cmd.Env = []string{"HOME=" + dir, "PATH=" + strings.TrimSpace(os.Getenv("PATH"))}
	child, err := browserproc.Start(cmd, dir)
	in.Close()
	out.Close()
	if err != nil {
		log.Print(err)
		return
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(write, c); done <- struct{}{} }()
	go func() { io.Copy(c, read); done <- struct{}{} }()
	select {
	case <-done:
	case <-child.Done():
	}
	c.Close()
	_ = write.Close()
	child.Stop(500 * time.Millisecond)
}
