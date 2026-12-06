package legacy

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func writeChapterFixture(t *testing.T, profile, markup string) string {
	t.Helper()
	directory := t.TempDir()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	entry, err := writer.CreateHeader(&zip.FileHeader{Name: "stage_chapter_reward.xml", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = entry.Write([]byte(markup))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	payload := output.Bytes()
	if err := os.WriteFile(filepath.Join(directory, "chapters.zip"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	digest := md5.Sum([]byte(markup))
	manifest, _ := json.Marshal(map[string]any{"profile": profile, "tables": []map[string]any{{"id": 27, "name": "stage_chapter_reward", "file": "chapters.zip", "md5": hex.EncodeToString(digest[:]), "size": len(payload)}}})
	if err := os.WriteFile(filepath.Join(directory, "manifest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestChapterInfoRealHTTPRequiresExplicitDevelopmentNoRewardDefinitions(t *testing.T) {
	const none = `<root><row category="0" chapter="0" main_reward_star="" main_reward_id=""/></root>`
	for _, test := range []struct {
		name, profile, markup string
		empty                 bool
	}{
		{"no configured rewards", "development-only", none, true},
		{"reward definitions", "development-only", `<root><row main_reward_star="3,6" main_reward_id="100,200"/></root>`, false},
		{"threshold without reward", "development-only", `<root><row main_reward_star="3" main_reward_id=""/></root>`, false},
		{"reward without threshold", "development-only", `<root><row main_reward_star="" main_reward_id="100"/></root>`, false},
		{"missing explicit list", "development-only", `<root><row main_reward_star=""/></root>`, false},
		{"mixed rows", "development-only", `<root><row main_reward_star="" main_reward_id=""/><row main_reward_star="3" main_reward_id="100"/></root>`, false},
		{"nondevelopment profile", "production", none, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, true)
			directory := writeChapterFixture(t, test.profile, test.markup)
			h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(directory))
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(h)
			defer server.Close()
			id, reply := probeShopHTTP(t, server, "getChapterInfo", 1383, f.request(950))
			if test.empty {
				if id != 1384 || !reply.Has(1) || reply.Has(2) {
					t.Fatal("explicit no-reward state did not return complete tail and empty chapter_info")
				}
				claim := f.request(951)
				claim.AddUint(2, 1)
				claim.AddUint(3, 3)
				id, reply = probeShopHTTP(t, server, "getChapterReward", 1385, claim)
				if id != 1000 || reply.Uint(2) != 10017 {
					t.Fatal("read-only chapter state accidentally enabled claiming")
				}
			} else if id != 1000 || reply.Uint(2) != 10017 {
				t.Fatal("defined or unproven rewards falsely returned an empty chapter state")
			}
			p, err := f.service.Get(f.player.ID)
			if err != nil || p.Coin != f.player.Coin || p.Gem != f.player.Gem || p.Revision != f.player.Revision {
				t.Fatal("read-only chapter probe or unsupported claim changed authoritative state")
			}
		})
	}
}

func TestBundledChapterRewardsAreExplicitlyAbsentAndMissingProviderFails(t *testing.T) {
	provider, err := loadTables(filepath.Join("..", "..", "configs", "tables"))
	if err != nil {
		t.Fatal(err)
	}
	if !provider.EmptyChapterRewards() {
		t.Fatal("current no-reward development chapter configuration was not recognized")
	}
	f := newFixture(t, true)
	assertError(t, call(f.handler, "getChapterInfo", f.request(952)), 952, 10017)
}
