package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathsRemainWithinWorkspace(t *testing.T) {
	root := t.TempDir()
	if _, e := Within(root, "runtime/data/db"); e != nil {
		t.Fatal(e)
	}
	if _, e := Within(root, "../other-game/db"); e == nil {
		t.Fatal("escaped game directory")
	}
	if _, e := Within(root, filepath.Dir(root)); e == nil {
		t.Fatal("accepted parent")
	}
}

func TestRejectRemoteAndUnknownConfig(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	for _, value := range []string{`{"http_addr":"0.0.0.0:30003"}`, `{"unknown_option":1}`, `{"data_file":"../other-game.db"}`, `{} {}`, `{"tcp_addr":"127.0.0.1:30004","tcp_public_addr":"localhost:30004"}`, `{"tcp_addr":"127.0.0.1:30004","tcp_public_addr":"[::ffff:127.0.0.1]:30004"}`, `{"tcp_addr":"127.0.0.1:30004","tcp_public_addr":"0.0.0.0:30004"}`} {
		if e := os.WriteFile(p, []byte(value), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := Load(root, "config.json"); e == nil {
			t.Fatalf("accepted invalid config %s", value)
		}
	}
}

func TestRejectDanglingLink(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "game")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	link := filepath.Join(root, "db")
	target := filepath.Join(parent, "not-created.db")
	if e := os.Symlink(target, link); e != nil {
		t.Skipf("symlink unavailable: %v", e)
	}
	if _, e := Within(root, link); e == nil {
		t.Fatal("accepted dangling link")
	}
	if _, e := os.Stat(target); !os.IsNotExist(e) {
		t.Fatal("unexpected target creation")
	}
}

func TestRejectInvalidListenerPortsAndMulticastRoomAddress(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.json")
	for _, value := range []string{
		`{"http_addr":"127.0.0.1:"}`,
		`{"http_addr":"127.0.0.1:0"}`,
		`{"http_addr":"127.0.0.1:65536"}`,
		`{"http_addr":"127.0.0.1:http"}`,
		`{"tcp_addr":"127.0.0.1:bad","tcp_public_addr":"127.0.0.1:30004"}`,
		`{"tcp_addr":"127.0.0.1:0","tcp_public_addr":"127.0.0.1:30004"}`,
		`{"tcp_addr":"127.0.0.1:30004","tcp_public_addr":"224.0.0.1:30004"}`,
	} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(root, "config.json"); err == nil {
			t.Fatalf("startup check accepted invalid address: %s", value)
		}
	}
}
