package legacy

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevelopmentActivityGlobalRejectsUnsafeTimingValues(t *testing.T) {
	const valid = `<root><row msg_timeout="25" bg_msg_timeout="25" activity_table_cd="60" normal_table_cd="300" notice_cd="300"/></root>`
	for _, field := range []struct{ name, value string }{
		{"msg_timeout", "25"}, {"bg_msg_timeout", "25"},
		{"activity_table_cd", "60"}, {"normal_table_cd", "300"}, {"notice_cd", "300"},
	} {
		for _, invalid := range []string{"", "0", "-1", "abc", "1.5", "25s", "4294968", "4294967295", "4294967296"} {
			t.Run(field.name+"="+invalid, func(t *testing.T) {
				data := strings.Replace(valid, field.name+`="`+field.value+`"`, field.name+`="`+invalid+`"`, 1)
				dir := writeActivityGlobalFixture(t, data)
				if _, err := loadTables(dir); err == nil || !strings.Contains(err.Error(), field.name) {
					t.Fatalf("unsafe client timing value was not rejected with field context: %v", err)
				}
			})
		}
		t.Run("missing "+field.name, func(t *testing.T) {
			data := strings.Replace(valid, " "+field.name+`="`+field.value+`"`, "", 1)
			if _, err := loadTables(writeActivityGlobalFixture(t, data)); err == nil || !strings.Contains(err.Error(), field.name) {
				t.Fatalf("missing client timing value was not rejected: %v", err)
			}
		})
	}
	for _, data := range []string{"<root/>", strings.Replace(valid, "/>", "/><row/>", 1)} {
		if _, err := loadTables(writeActivityGlobalFixture(t, data)); err == nil || !strings.Contains(err.Error(), "exactly one row") {
			t.Fatalf("ambiguous development timeout row was not rejected: %v", err)
		}
	}
}

func TestDevelopmentActivityGlobalAcceptsPositiveNativeTimingSeconds(t *testing.T) {
	// Validation follows the native seconds-to-uint32-milliseconds conversion, without
	// inventing an original remote minimum or enforcing our chosen fallback value.
	for _, value := range []string{"1", "25", "4294967"} {
		t.Run(value, func(t *testing.T) {
			data := `<root><row msg_timeout="` + value + `" bg_msg_timeout="` + value +
				`" activity_table_cd="` + value + `" normal_table_cd="` + value + `" notice_cd="` + value + `"/></root>`
			if _, err := loadTables(writeActivityGlobalFixture(t, data)); err != nil {
				t.Fatalf("valid positive native timeout rejected: %v", err)
			}
		})
	}
}

func TestBundledActivityGlobalReusesNativeMissingTableTimeoutFallback(t *testing.T) {
	provider, err := loadTables(filepath.Join("..", "..", "configs", "tables"))
	if err != nil {
		t.Fatal(err)
	}
	table, ok := provider.Lookup("activity_global")
	if !ok || table.ActivityInfo == "" || len(table.Data) != 0 {
		t.Fatal("activity_global must use raw activity XML transport")
	}
	var document struct {
		Rows []struct {
			Message    uint32 `xml:"msg_timeout,attr"`
			Background uint32 `xml:"bg_msg_timeout,attr"`
			ActivityCD uint32 `xml:"activity_table_cd,attr"`
			NormalCD   uint32 `xml:"normal_table_cd,attr"`
			NoticeCD   uint32 `xml:"notice_cd,attr"`
		} `xml:"row"`
	}
	if err := xml.Unmarshal([]byte(table.ActivityInfo), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Rows) != 1 || document.Rows[0].Message != 25 || document.Rows[0].Background != 25 {
		t.Fatal("development XML timeouts must be 25 seconds, converted by native loader to 25000ms missing-table fallback")
	}
	if document.Rows[0].ActivityCD != 60 || document.Rows[0].NormalCD != 300 || document.Rows[0].NoticeCD != 300 {
		t.Fatal("development XML cooldowns must be 60/300/300 seconds, matching native constructor defaults")
	}
	// loadTables has also checked the source, raw payload, size and XML MD5.
}

func writeActivityGlobalFixture(t *testing.T, data string) string {
	t.Helper()
	dir, _, _, _ := writeTableFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "activity_global.xml"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, value := range manifest["tables"].([]any) {
		record := value.(map[string]any)
		if record["name"] == "activity_global" {
			digest := md5.Sum([]byte(data))
			record["md5"] = hex.EncodeToString(digest[:])
			record["size"] = len(data)
		}
	}
	manifestData, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
