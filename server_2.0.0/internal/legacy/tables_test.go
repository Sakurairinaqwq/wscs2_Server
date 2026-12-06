package legacy

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wscs2/internal/protocol"
)

func writeTableFixture(t *testing.T) (string, string, []byte, []byte) {
	t.Helper()
	dir := t.TempDir()
	xmlData := []byte("<?xml version=\"1.0\"?><root><row id=\"1001\" res=\"golfgti\"/></root>")
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	file, err := writer.CreateHeader(&zip.FileHeader{Name: "car.xml", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write(xmlData)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	digest := md5.Sum(xmlData)
	md5Text := hex.EncodeToString(digest[:])
	if err := os.WriteFile(filepath.Join(dir, "car.zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "car.xml"), xmlData, 0o600); err != nil {
		t.Fatal(err)
	}
	activity := []byte(`<root><row msg_timeout="25" bg_msg_timeout="25" activity_table_cd="60" normal_table_cd="300" notice_cd="300"/></root>`)
	if err := os.WriteFile(filepath.Join(dir, "activity_global.xml"), activity, 0o600); err != nil {
		t.Fatal(err)
	}
	activityHash := md5.Sum(activity)
	manifest := map[string]any{"profile": "development-only", "tables": []map[string]any{
		{"id": 0, "name": "car", "file": "car.zip", "source": "car.xml", "size": len(data), "md5": md5Text, "activity": false},
		{"id": 58, "name": "activity_global", "file": "activity_global.xml", "source": "activity_global.xml", "size": len(activity), "md5": hex.EncodeToString(activityHash[:]), "activity": true},
	}}
	manifestData, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, md5Text, data, activity
}

func TestTableZIPAndActivityTransportAndMD5Cache(t *testing.T) {
	f := newFixture(t, true)
	dir, md5Text, zipData, activityData := writeTableFixture(t)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	req := f.request(60)
	req.AddString(2, "car")
	req.AddString(3, "")
	id, msg := frame(t, call(h, "getTable", req))
	if id != 1104 || msg.String(2) != md5Text || !msg.Has(3) || !msg.Has(4) || !bytes.Equal(msg.Bytes(4), zipData) {
		t.Fatalf("normal table transport mismatch: %d %v", id, msg)
	}
	content, err := firstZipXML(msg.Bytes(4))
	if err != nil || !bytes.Contains(content, []byte("golfgti")) {
		t.Fatal("normal table response is not the configured ZIP")
	}
	req = f.request(61)
	req.AddString(2, "car")
	req.AddString(3, md5Text)
	id, msg = frame(t, call(h, "getTable", req))
	if id != 1104 || !msg.Has(3) || !msg.Has(4) || len(msg.Bytes(4)) != 0 || msg.String(2) != md5Text {
		t.Fatal("MD5 cache hit omitted required fields or resent payload")
	}
	req = f.request(62)
	req.AddString(2, "activity_global")
	req.AddString(3, "")
	id, msg = frame(t, call(h, "getTable", req))
	if id != 1104 || msg.String(3) != string(activityData) || !msg.Has(4) || len(msg.Bytes(4)) != 0 {
		t.Fatal("activity table did not use required plain-markup transport")
	}
	missing := f.request(63)
	missing.AddString(2, "unknown-table")
	missing.AddString(3, "")
	assertError(t, call(h, "getTable", missing), 63, 10003)
}

func TestGetDataIsCompleteTableDifferenceCatalog(t *testing.T) {
	f := newFixture(t, true)
	dir, md5Text, zipData, activityData := writeTableFixture(t)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	empty := f.request(70)
	id, msg := frame(t, call(h, "getData", empty))
	results := decodeDataInfos(t, msg)
	if id != 1176 || len(results) != 1 || results[0].String(1) != "car" {
		t.Fatal("cold client did not receive static tables only; activity names must never enter this queue")
	}
	if results[0].String(2) != md5Text || results[0].Uint(3) != uint64(len(zipData)) {
		t.Fatal("catalog metadata did not use source MD5 and payload size")
	}
	activityHash := md5.Sum(activityData)
	requestData := func(flow uint64, carMD5 string) protocol.Message {
		body := requestBody(f.token, flow)
		var info protocol.Message
		info.AddString(1, "car")
		info.AddString(2, carMD5)
		info.AddUint(3, 0)
		body.AddMessage(2, info)
		var activity protocol.Message
		activity.AddString(1, "activity_global")
		activity.AddString(2, hex.EncodeToString(activityHash[:]))
		activity.AddUint(3, 0)
		body.AddMessage(2, activity)
		return body
	}
	id, msg = frame(t, call(h, "getData", requestData(71, "stale")))
	results = decodeDataInfos(t, msg)
	if id != 1176 || len(results) != 1 || results[0].String(1) != "car" || results[0].String(2) != md5Text {
		t.Fatalf("single stale table did not return exactly one change: %d %v", id, results)
	}
	// The native consumer uses file_name directly as getTable.table_name.
	getTable := f.request(72)
	getTable.AddString(2, results[0].String(1))
	getTable.AddString(3, "stale")
	id, tableReply := frame(t, call(h, "getTable", getTable))
	if id != 1104 || !bytes.Equal(tableReply.Bytes(4), zipData) {
		t.Fatal("catalog name could not be passed directly to getTable")
	}
	id, msg = frame(t, call(h, "getData", requestData(73, md5Text)))
	if id != 1176 || msg.Has(2) {
		t.Fatal("fully matching cache received unnecessary table updates")
	}
}

func decodeDataInfos(t *testing.T, message protocol.Message) []protocol.Message {
	t.Helper()
	var infos []protocol.Message
	for _, field := range message {
		if field.Number == 2 {
			info, err := protocol.Decode(field.Data)
			if err != nil {
				t.Fatal(err)
			}
			infos = append(infos, info)
		}
	}
	return infos
}

func TestTableManifestRejectsEscapeCorruptionAndBadMarkup(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(map[string]any, string)
	}{
		{"relative escape", func(m map[string]any, _ string) { m["file"] = "../car.zip" }},
		{"absolute path", func(m map[string]any, _ string) { m["file"] = `C:\car.zip` }},
		{"wrong MD5", func(m map[string]any, _ string) { m["md5"] = "00000000000000000000000000000000" }},
		{"wrong size", func(m map[string]any, _ string) { m["size"] = 123456 }},
		{"not ZIP", func(_ map[string]any, dir string) {
			_ = os.WriteFile(filepath.Join(dir, "car.zip"), []byte("not ZIP"), 0o600)
		}},
		{"source mismatch", func(_ map[string]any, dir string) {
			_ = os.WriteFile(filepath.Join(dir, "car.xml"), []byte("<different/>"), 0o600)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, _, _, _ := writeTableFixture(t)
			file := filepath.Join(dir, "manifest.json")
			data, _ := os.ReadFile(file)
			var manifest map[string]any
			_ = json.Unmarshal(data, &manifest)
			first := manifest["tables"].([]any)[0].(map[string]any)
			test.mutate(first, dir)
			data, _ = json.Marshal(manifest)
			_ = os.WriteFile(file, data, 0o600)
			if _, err := loadTables(dir); err == nil {
				t.Fatal("invalid manifest was accepted")
			}
		})
	}
	for _, bad := range [][]byte{[]byte("<root>"), []byte("<a/><b/>"), []byte("<a/>garbage"), []byte("{} garbage"), {0xff}} {
		if err := validateMarkup(bad); err == nil {
			t.Errorf("invalid markup accepted: %q", bad)
		}
	}
	for _, good := range [][]byte{[]byte("<root><row/></root>"), []byte(`{"rows":[{"id":1}]}`)} {
		if err := validateMarkup(good); err != nil {
			t.Errorf("native-supported markup rejected: %q: %v", good, err)
		}
	}
}

func TestBundledDevelopmentTablesPassStartupValidation(t *testing.T) {
	provider, err := loadTables(filepath.Join("..", "..", "configs", "tables"))
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.tables) != 59 {
		t.Fatalf("development manifest contains %d tables; expected 59 recovered names", len(provider.tables))
	}
	if table, ok := provider.Lookup("car"); !ok || len(table.Data) == 0 || table.MD5 == "" {
		t.Fatal("car development table unavailable")
	}
}

func TestBundledColdClientReceives56StaticTablesAndExcludesIndependentActivitiesAndRobots(t *testing.T) {
	f := newFixture(t, true)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(filepath.Join("..", "..", "configs", "tables")))
	if err != nil {
		t.Fatal(err)
	}
	id, reply := frame(t, call(h, "getData", f.request(80)))
	infos := decodeDataInfos(t, reply)
	if id != 1176 || len(infos) != 56 {
		t.Fatalf("cold client got %d/%d tables; expected 1176/56", id, len(infos))
	}
	if infos[len(infos)-1].String(1) != "car_collect" {
		t.Fatal("last static table is not ID 56 car_collect")
	}
	matching := f.request(81)
	for _, info := range infos {
		if name := info.String(1); name == "" || filepath.Ext(name) != "" || bytes.ContainsAny([]byte(name), "/\\") {
			t.Fatalf("catalog exposed a server filename instead of a plain table name: %q", name)
		}
		if info.String(1) == "activity_center" || info.String(1) == "activity_global" || info.String(1) == "pvp_channel_robot" {
			t.Fatal("activity or independent robot table entered the static-update queue")
		}
		matching.AddMessage(2, info)
	}
	id, reply = frame(t, call(h, "getData", matching))
	if id != 1176 || reply.Has(2) {
		t.Fatal("matching 56-static-table cache was not recognized")
	}
}

type unfilteredTableCatalog struct {
	TableProvider
	all []TableInfo
}

func (c unfilteredTableCatalog) ListTables() []TableInfo { return c.all }

func TestCustom59TableCatalogCannotInjectNativeUnsafeUpdateIDs(t *testing.T) {
	f := newFixture(t, true)
	directory := filepath.Join("..", "..", "configs", "tables")
	provider, err := loadTables(directory)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(directory, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest tableManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	var all []TableInfo
	for _, record := range manifest.Tables {
		all = append(all, TableInfo{ID: record.ID, Name: record.Name, MD5: record.MD5, Size: record.Size})
	}
	if len(all) != 59 {
		t.Fatal("regression fixture must contain the three independent tables as well as static updates")
	}
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTableProvider(unfilteredTableCatalog{TableProvider: provider, all: all}))
	if err != nil {
		t.Fatal(err)
	}
	id, reply := frame(t, call(h, "getData", f.request(890)))
	infos := decodeDataInfos(t, reply)
	if id != 1176 || len(infos) != 56 {
		t.Fatalf("custom provider bypassed native update registry guard: %d/%d", id, len(infos))
	}
	for _, info := range infos {
		switch info.String(1) {
		case "activity_center", "activity_global", "pvp_channel_robot":
			t.Fatal("custom provider injected a table handled outside the native static update queue")
		}
	}
	if infos[len(infos)-1].String(1) != "car_collect" {
		t.Fatal("static update registry lost its final valid table")
	}
	// Filtering update enumeration must not disable independent activity fetch.
	body := f.request(891)
	body.AddString(2, "activity_global")
	body.AddString(3, "")
	id, _ = frame(t, call(h, "getTable", body))
	if id != 1104 {
		t.Fatal("independent activity table was removed instead of only excluded from updates")
	}
}
