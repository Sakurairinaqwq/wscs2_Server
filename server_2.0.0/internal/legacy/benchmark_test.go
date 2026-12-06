package legacy

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"wscs2/internal/auth"
	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/storage"
)

func benchmarkHandler(b *testing.B) (*handler, game.Player, string) {
	b.Helper()
	db, err := storage.Open(filepath.Join(b.TempDir(), "legacy-benchmark.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	rules := game.DefaultRules()
	car := rules.Cars[rules.StarterCar]
	car.LegacyID = 1001
	car.DefaultPaintID, car.DefaultTirebossID = 2001, 3001
	car.DefaultEquipIDs = []uint32{6001, 6002, 6003, 6004, 6005, 6006}
	rules.Cars[rules.StarterCar] = car
	service := game.New(db, rules)
	p, err := service.Login("legacy-benchmark-player")
	if err != nil {
		b.Fatal(err)
	}
	sessions := auth.New(db, time.Hour)
	token, err := sessions.Issue(p.ID)
	if err != nil {
		b.Fatal(err)
	}
	h, err := New(service, sessions, "http://127.0.0.1")
	if err != nil {
		b.Fatal(err)
	}
	return h.(*handler), p, token
}

func BenchmarkSchemaValidation(b *testing.B) {
	h, p, token := benchmarkHandler(b)
	req := request{uid: p.ID, token: token, version: "2.0.0", channel: "TXYSDK"}
	user, err := h.userInfo(req, p).result()
	if err != nil {
		b.Fatal(err)
	}
	player, err := h.playerInfo(req, p).result()
	if err != nil {
		b.Fatal(err)
	}
	for _, test := range []struct {
		name string
		msg  protocol.Message
	}{
		{"Head", requestHead(token, 1)},
		{"Player", player},
		{"UserInfo", user},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := h.schema.validate(test.name, test.msg, 0); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkLegacyUserInfo(b *testing.B) {
	h, _, token := benchmarkHandler(b)
	body := requestBody(token, 1).Marshal()
	data := encodeFrame(1171, body)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			r := httptest.NewRequest(http.MethodPost, "/getUserInfo", bytes.NewReader(data))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if data := w.Body.Bytes(); w.Code != http.StatusOK || len(data) < 8 || !bytes.Equal(data[4:8], []byte{0, 0, 4, 148}) {
				b.Error("legacy user-info benchmark failed")
			}
		}
	})
}
