// Package bootstrap implements bootstrap JSON/form routes recovered from the APK.
package bootstrap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"wscs2/internal/auth"
	"wscs2/internal/game"
)

type Config struct {
	BaseURL     string
	LegacyGuest bool
}
type Handler struct {
	config   Config
	game     *game.Service
	sessions *auth.Manager
}

func New(c Config, g *game.Service, s *auth.Manager) http.Handler {
	h := &Handler{config: c, game: g, sessions: s}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/check_server", func(w http.ResponseWriter, r *http.Request) { respond(w, map[string]any{"status": false}) })
	mux.HandleFunc("/api/notice", func(w http.ResponseWriter, r *http.Request) { respond(w, map[string]any{"status": false, "url": ""}) })
	mux.HandleFunc("/api/get_update_url", func(w http.ResponseWriter, r *http.Request) { respond(w, map[string]any{"status": 0, "url": ""}) })
	mux.HandleFunc("/api/get_server_list", h.serverList)
	mux.HandleFunc("POST /api/user/guest", h.guest)
	mux.HandleFunc("POST /api/anysdk/login", h.sdkGuest)
	return mux
}

func (h *Handler) serverList(w http.ResponseWriter, r *http.Request) {
	base := h.config.BaseURL
	respond(w, map[string]any{"status": "ok", "group": true, "server_list": []any{map[string]any{
		"id": 1, "name": "我是车神2 · 本地重建", "server_status": 1, "server_status_osusume": true,
		"game_server": base, "game_server_api": base, "account_server": base, "web_server": base,
		"pay_server": "", "quick_pay_server": "", "huawei_pay_server": "", "alipay_pay_server": "",
	}}})
}

func (h *Handler) guest(w http.ResponseWriter, r *http.Request) {
	if !h.config.LegacyGuest {
		respondStatus(w, http.StatusForbidden, map[string]any{"status": "fail", "error": "legacy guest disabled"})
		return
	}
	if e := r.ParseForm(); e != nil {
		respondStatus(w, http.StatusBadRequest, map[string]any{"status": "fail"})
		return
	}
	id := r.PostForm.Get("deviceid")
	if r.PostForm.Get("gameid") != "cs2" || len(id) < 1 || len(id) > 256 || !utf8.ValidString(id) || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		respondStatus(w, http.StatusBadRequest, map[string]any{"status": "fail", "error": "invalid gameid/deviceid"})
		return
	}
	deviceHash := sha256.Sum256([]byte(id))
	p, e := h.game.Login("apk-device:" + hex.EncodeToString(deviceHash[:]))
	if e != nil {
		respondStatus(w, http.StatusInternalServerError, map[string]any{"status": "fail"})
		return
	}
	if p.ID == 0 || p.ID > math.MaxUint32 {
		// This APK's HTTP guest reader selects Read(uint32), which does not
		// coerce JSON strings. Do not truncate a wider persisted player ID or
		// issue a session that the client cannot associate with its account.
		respondStatus(w, http.StatusInternalServerError, map[string]any{"status": "fail", "code": 10001, "error": "account ID exceeds client range"})
		return
	}
	token, e := h.sessions.Issue(p.ID)
	if e != nil {
		respondStatus(w, http.StatusInternalServerError, map[string]any{"status": "fail"})
		return
	}
	respond(w, map[string]any{"status": "ok", "account": map[string]any{"uid": uint32(p.ID), "token": token}})
}

// sdkGuest provides the recovered guest-platform adapter for local development.
// It does not validate Tencent credentials or call the original SDK service.
func (h *Handler) sdkGuest(w http.ResponseWriter, r *http.Request) {
	if !h.config.LegacyGuest {
		sdkFailure(w, http.StatusForbidden, "local SDK adapter disabled")
		return
	}
	if err := r.ParseForm(); err != nil {
		sdkFailure(w, http.StatusBadRequest, "invalid SDK form")
		return
	}
	form := r.PostForm
	id := form.Get("openid")
	if form.Get("plugin_id") != "328" || form.Get("channel") != "TXYSDK" || form.Get("platform") != "7" ||
		len(id) == 0 || len(id) > 256 || !utf8.ValidString(id) || strings.TrimSpace(id) == "" || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		sdkFailure(w, http.StatusBadRequest, "unsupported or invalid local SDK identity")
		return
	}
	idHash := sha256.Sum256([]byte(id))
	player, err := h.game.Login("apk-sdk:" + hex.EncodeToString(idHash[:]))
	if err != nil {
		sdkFailure(w, http.StatusInternalServerError, "could not create local SDK player")
		return
	}
	token, err := h.sessions.Issue(player.ID)
	if err != nil {
		sdkFailure(w, http.StatusInternalServerError, "could not issue local SDK session")
		return
	}
	uid := strconv.FormatUint(player.ID, 10)
	ext, err := json.Marshal(map[string]any{"account": map[string]string{"uid": uid, "token": token}})
	if err != nil {
		sdkFailure(w, http.StatusInternalServerError, "could not encode local SDK account")
		return
	}
	respond(w, map[string]any{"status": "ok", "common": map[string]string{"uid": uid}, "ext": string(ext)})
}

func sdkFailure(w http.ResponseWriter, status int, reason string) {
	respondStatus(w, status, map[string]any{"status": "fail", "data": map[string]any{"error_no": 10001, "error": reason}})
}

func respond(w http.ResponseWriter, value any) {
	respondStatus(w, http.StatusOK, value)
}

func respondStatus(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
