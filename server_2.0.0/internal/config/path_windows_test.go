//go:build windows

package config

import (
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// Directory junctions do not require the symlink privilege on Windows, so this
// also exercises reparse-point isolation on standard user accounts.
func TestRejectDirectoryJunction(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "game")
	target := filepath.Join(parent, "outside")
	for _, path := range []string{root, target} {
		if e := os.Mkdir(path, 0700); e != nil {
			t.Fatal(e)
		}
	}
	link := filepath.Join(root, "runtime")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	command := "$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path " + quote(link) + " -Target " + quote(target) + " | Out-Null"
	chars := utf16.Encode([]rune(command))
	bytes := make([]byte, len(chars)*2)
	for i, c := range chars {
		binary.LittleEndian.PutUint16(bytes[i*2:], c)
	}
	output, e := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(bytes)).CombinedOutput()
	if e != nil {
		t.Fatalf("create test junction: %v %s", e, output)
	}
	if _, e = Within(root, filepath.Join(link, "game.db")); e == nil {
		t.Fatal("accepted junction outside workspace")
	}
	if _, e = os.Stat(filepath.Join(target, "game.db")); !os.IsNotExist(e) {
		t.Fatal("unexpected file outside workspace")
	}
}

func TestRejectCDriveAliasesWithoutOpeningFiles(t *testing.T) {
	for _, path := range []string{`C:\unused`, `c:\unused`, `\\?\C:\unused`, `\\localhost\C$\unused`, `\\?\UNC\localhost\C$\unused`} {
		if !blockedVolume(path) {
			t.Fatalf("accepted blocked volume %q", path)
		}
	}
	if blockedVolume(`D:\game`) {
		t.Fatal("rejected D drive")
	}
}
