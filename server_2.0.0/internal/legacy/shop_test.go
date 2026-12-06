package legacy

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"wscs2/internal/protocol"
)

func writeShopFixture(t *testing.T, profile, shop, iap, vip string) string {
	t.Helper()
	directory := t.TempDir()
	var records []map[string]any
	for _, item := range []struct {
		id        uint32
		name, xml string
	}{{46, "shop_android", shop}, {11, "iap_android", iap}, {13, "iap_vipcard", vip}} {
		if item.xml == "" {
			continue
		}
		var output bytes.Buffer
		writer := zip.NewWriter(&output)
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: item.name + ".xml", Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte(item.xml))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		payload := output.Bytes()
		if err := os.WriteFile(filepath.Join(directory, item.name+".zip"), payload, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, item.name+".xml"), []byte(item.xml), 0600); err != nil {
			t.Fatal(err)
		}
		digest := md5.Sum([]byte(item.xml))
		records = append(records, map[string]any{"id": item.id, "name": item.name, "file": item.name + ".zip", "source": item.name + ".xml", "md5": hex.EncodeToString(digest[:]), "size": len(payload)})
	}
	manifest, _ := json.Marshal(map[string]any{"profile": profile, "tables": records})
	if err := os.WriteFile(filepath.Join(directory, "manifest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func probeShopHTTP(t *testing.T, server *httptest.Server, route string, id uint32, body protocol.Message) (uint32, protocol.Message) {
	t.Helper()
	response, err := http.Post(server.URL+"/game/"+route, "application/x-www-form-urlencoded", bytes.NewReader(encodeFrame(id, body.Marshal())))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || response.StatusCode != 200 || len(data) < 8 || int(binary.BigEndian.Uint32(data[:4])) != len(data)-8 {
		t.Fatal("real HTTP probe did not return a bounded protocol envelope")
	}
	message, err := protocol.Decode(data[8:])
	if err != nil {
		t.Fatal(err)
	}
	return binary.BigEndian.Uint32(data[4:8]), message
}

func TestNormalShopRealHTTPRequiresHiddenDevelopmentCatalogAndDisabledPayments(t *testing.T) {
	const hidden = `<root><row store_display="0" name="Hidden dev item" price="100" /></root>`
	const disabledIAP = `<root><row id="1" Product_Id="0" Product_Name="" Product_Price="0" Product_Count="0" iap_code_cmg="" /></root>`
	const disabledVIP = `<root><row id="1" duration="0" interval="0" reward="" /></root>`
	for _, test := range []struct {
		name, profile, shop, iap, vip string
		empty                         bool
	}{
		{"hidden development", "development-only", hidden, disabledIAP, disabledVIP, true},
		{"visible product", "development-only", `<root><row store_display="1" /></root>`, disabledIAP, disabledVIP, false},
		{"mixed visibility", "development-only", `<root><row store_display="0"/><row store_display="1"/></root>`, disabledIAP, disabledVIP, false},
		{"unspecified visibility", "development-only", `<root><row /></root>`, disabledIAP, disabledVIP, false},
		{"active product", "development-only", hidden, `<root><row id="1" Product_Id="600" Product_Price="10" Product_Count="100" /></root>`, disabledVIP, false},
		{"active payment code", "development-only", hidden, `<root><row id="1" Product_Id="0" iap_code_cmg="enabled-product" /></root>`, disabledVIP, false},
		{"active VIP reward", "development-only", hidden, disabledIAP, `<root><row id="1" duration="30" reward="500" /></root>`, false},
		{"nondevelopment profile", "production", hidden, disabledIAP, disabledVIP, false},
		{"missing IAP proof", "development-only", hidden, "", disabledVIP, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, true)
			directory := writeShopFixture(t, test.profile, test.shop, test.iap, test.vip)
			h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(directory))
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(h)
			defer server.Close()
			id, reply := probeShopHTTP(t, server, "initNormalShop", 1329, f.request(900))
			if test.empty {
				if id != 1330 || !reply.Has(1) || reply.Has(2) || reply.Has(3) {
					t.Fatal("proven hidden shop did not return complete tail and empty normal/charge lists")
				}
				buy := f.request(901)
				buy.AddUint(2, 0)
				buy.AddUint(3, 1)
				buy.AddUint(4, 1)
				id, reply = probeShopHTTP(t, server, "buyItem", 1129, buy)
				if id != 1000 || reply.Uint(2) != 10017 {
					t.Fatal("empty read-only shop accidentally enabled purchasing")
				}
			} else if id != 1000 || reply.Uint(2) != 10017 {
				t.Fatalf("unproven/visible shop falsely returned empty success: id=%d", id)
			}
			p, err := f.service.Get(f.player.ID)
			if err != nil || p.Coin != f.player.Coin || p.Gem != f.player.Gem || p.Revision != f.player.Revision {
				t.Fatal("shop initialization or unsupported purchase changed player state")
			}
		})
	}
}

func TestBundledShopExplicitlyQualifiesAsHiddenAndMissingProviderFails(t *testing.T) {
	provider, err := loadTables(filepath.Join("..", "..", "configs", "tables"))
	if err != nil {
		t.Fatal(err)
	}
	if !provider.EmptyNormalShop() {
		t.Fatal("bundled hidden development shop/payment placeholders were not recognized")
	}
	f := newFixture(t, true)
	assertError(t, call(f.handler, "initNormalShop", f.request(902)), 902, 10017)
}
