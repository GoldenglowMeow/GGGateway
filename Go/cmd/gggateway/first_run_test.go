package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/gateway"
)

func TestContainerStoreError(t *testing.T) {
	for _, cause := range []error{os.ErrPermission, syscall.EROFS} {
		err := containerStoreError("/data", &os.PathError{Op: "open", Path: "/data/master.key", Err: cause})
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "UID") {
			t.Fatal(err)
		}
	}
	if err := containerStoreError("/data", os.ErrNotExist); err != os.ErrNotExist {
		t.Fatal(err)
	}
}

func TestSSHExample(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "192.0.2.2 345 192.0.2.3 22")
	t.Setenv("USER", "alice")
	if got := sshExample("http://127.0.0.1:19090"); got != "ssh -N -L 19090:127.0.0.1:19090 alice@server" {
		t.Fatal(got)
	}
	if sshExample("http://192.168.1.1:19090") != "" {
		t.Fatal("LAN address suggested SSH")
	}
	t.Setenv("USER", "with spaces")
	if !strings.HasSuffix(sshExample("http://[::1]:18081"), "18081:[::1]:18081 user@server") {
		t.Fatal("bad loopback command")
	}
}

func TestAdminHelpUsesActualOptions(t *testing.T) {
	t.Setenv("GG_MANAGED", "")
	if cmd := startupAdminCommand("/data/case 1", "127.0.0.1:18082"); !strings.HasSuffix(cmd, " admin --data '/data/case 1' --admin 127.0.0.1:18082") {
		t.Fatal(cmd)
	}
	t.Setenv("GG_MANAGED", "1")
	if startupAdminCommand("", "") != "ggg admin" {
		t.Fatal("managed command")
	}
}

func TestPortAdviceNamesTheConflictingListener(t *testing.T) {
	t.Setenv("GG_MANAGED", "1")
	o := gateway.Options{Port: 18082, AdminPort: 18083}
	if got := portAdvice(o, 0); !strings.Contains(got, "ggg config --port 18083") {
		t.Fatal(got)
	}
	o.DualPort = true
	if got := portAdvice(o, 0); !strings.Contains(got, "ggg config --admin-port 18084") {
		t.Fatal(got)
	}
	if got := portAdvice(o, 19500); !strings.Contains(got, "--admin ") || strings.Contains(got, "ggg config") {
		t.Fatal(got)
	}
}

func TestOfflineChangeOnlyTheAdminPort(t *testing.T) {
	t.Setenv("GG_MASTER_KEY", "")
	dir := t.TempDir()
	store, err := gateway.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	c, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if initializeDeployment(store, c, dir, false, 0, 18082, false) == nil {
		t.Fatal("silently changed a single-port deployment")
	}
	bind := func() (net.Listener, int) {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln, ln.Addr().(*net.TCPAddr).Port
	}
	service, api := bind()
	defer service.Close()
	blocked, admin := bind()
	defer blocked.Close()
	c.Options.DualPort, c.Options.Port, c.Options.AdminPort = true, api, admin
	if err := store.Save(c); err != nil {
		t.Fatal(err)
	}
	other, next := bind()
	other.Close()
	c, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []struct {
		port, admin int
		docker      bool
	}{
		{0, api, false}, {0, 1024, false}, {0, 65536, false}, {0, next, true}, {next, next, false}, {next, api, false},
	} {
		if initializeDeployment(store, c, dir, args.docker, args.port, args.admin, false) == nil {
			t.Fatalf("accepted %+v", args)
		}
		stored, err := store.Load()
		if err != nil || stored.Options != c.Options {
			t.Fatal("port check updated part of the config", err)
		}
	}
	if err := initializeDeployment(store, c, dir, false, 0, next, false); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Load()
	if err != nil || updated.Options.Port != api || updated.Options.ConsolePort() != next {
		t.Fatal("the admin port alone should change", err)
	}
}

func TestDeploymentCheckNeverCreatesFiles(t *testing.T) {
	t.Setenv("GG_ADMIN_KEY", "")
	t.Setenv("GG_ADMIN_KEY_FILE", "")
	dir := filepath.Join(t.TempDir(), "data")
	if ok, err := deploymentConfigured(dir); ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("check initialized the volume")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admin.key"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := deploymentConfigured(dir); !ok || err != nil {
		t.Fatal("existing file not recognized", err)
	}
	t.Setenv("GG_ADMIN_KEY_FILE", "external")
	if ok, err := deploymentConfigured(t.TempDir()); !ok || err != nil {
		t.Fatal("external config not recognized", err)
	}
}
