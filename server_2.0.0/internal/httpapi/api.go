// Package httpapi exposes the local reconstruction's inspectable JSON API.
package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"wscs2/internal/auth"
	"wscs2/internal/game"
)

type API struct {
	game      *game.Service
	sessions  *auth.Manager
	catalog   any
	resources json.RawMessage
}

func New(service *game.Service, sessions *auth.Manager, rules game.Rules, resources []byte) http.Handler {
	a := &API{game: service, sessions: sessions, catalog: rules, resources: resources}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/catalog", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.catalog) })
	mux.HandleFunc("GET /v1/resources", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.resources) })
	mux.HandleFunc("POST /v1/guests", a.newGuest)
	mux.Handle("GET /v1/player", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) { p, e := a.game.Get(uid); a.result(w, p, e) }))
	mux.Handle("DELETE /v1/session", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		a.result(w, map[string]bool{"revoked": true}, a.sessions.Revoke(bearer(r)))
	}))
	mux.Handle("POST /v1/player/name", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			Name string `json:"name"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		p, e := a.game.Rename(uid, body.Name)
		a.result(w, p, e)
	}))
	mux.Handle("POST /v1/player/icon", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			Icon uint32 `json:"icon"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		p, e := a.game.SetIcon(uid, body.Icon)
		a.result(w, p, e)
	}))
	mux.Handle("POST /v1/player/tutorial", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			ID uint32 `json:"id"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		p, e := a.game.SetTutorial(uid, body.ID)
		a.result(w, p, e)
	}))
	mux.Handle("POST /v1/player/guide", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			Step uint32 `json:"step"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		p, e := a.game.SetGuideStep(uid, body.Step)
		a.result(w, p, e)
	}))
	for _, op := range []string{"buy", "select", "upgrade"} {
		mux.Handle("POST /v1/garage/"+op, a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
			var body struct {
				CarID string `json:"car_id"`
			}
			if !readJSON(w, r, &body) {
				return
			}
			var p game.Player
			var e error
			switch op {
			case "buy":
				p, e = a.game.BuyCar(uid, body.CarID)
			case "select":
				p, e = a.game.SelectCar(uid, body.CarID)
			case "upgrade":
				p, e = a.game.UpgradeCar(uid, body.CarID)
			}
			a.result(w, p, e)
		}))
	}
	mux.Handle("POST /v1/races/start", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			StageID string `json:"stage_id"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		race, e := a.game.StartRace(uid, body.StageID)
		a.result(w, race, e)
	}))
	mux.Handle("POST /v1/races/finish", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			Ticket     string `json:"ticket"`
			DurationMS uint32 `json:"duration_ms"`
			Won        bool   `json:"won"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		result, e := a.game.FinishRace(uid, body.Ticket, body.DurationMS, body.Won)
		a.result(w, result, e)
	}))
	mux.Handle("POST /v1/races/abort", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		var body struct {
			Ticket string `json:"ticket"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		p, e := a.game.AbortRace(uid, body.Ticket)
		a.result(w, p, e)
	}))
	mux.Handle("POST /v1/rewards/daily", a.authorized(func(w http.ResponseWriter, r *http.Request, uid uint64) {
		p, e := a.game.ClaimDaily(uid)
		a.result(w, p, e)
	}))
	return mux
}

func (a *API) newGuest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Name != "" {
		name, err := a.game.ValidateName(body.Name)
		if err != nil {
			a.result(w, nil, err)
			return
		}
		body.Name = name
	}
	var id [32]byte
	if _, e := rand.Read(id[:]); e != nil {
		a.result(w, nil, e)
		return
	}
	p, e := a.game.Login("guest:" + hex.EncodeToString(id[:]))
	if e != nil {
		a.result(w, nil, e)
		return
	}
	if body.Name != "" {
		p, e = a.game.Rename(p.ID, body.Name)
		if e != nil {
			a.result(w, nil, e)
			return
		}
	}
	token, e := a.sessions.Issue(p.ID)
	if e != nil {
		a.result(w, nil, e)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "player": p})
}

func bearer(r *http.Request) string {
	value := r.Header.Get("Authorization")
	if !strings.HasPrefix(value, "Bearer ") {
		return ""
	}
	return strings.TrimPrefix(value, "Bearer ")
}
func (a *API) authorized(fn func(http.ResponseWriter, *http.Request, uint64)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, ok := a.sessions.Validate(bearer(r))
		if !ok {
			writeJSON(w, 401, map[string]any{"error": "invalid or expired session", "code": 10001})
			return
		}
		fn(w, r, uid)
	})
}
func (a *API) result(w http.ResponseWriter, value any, err error) {
	if err != nil {
		var e *game.Error
		if errors.As(err, &e) {
			writeJSON(w, 409, map[string]any{"error": e.Message, "code": e.Code})
		} else {
			writeJSON(w, 500, map[string]any{"error": "internal error", "code": 10017})
		}
		return
	}
	writeJSON(w, 200, value)
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func readJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(value); e != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return false
	}
	var trailing any
	if e := d.Decode(&trailing); e != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "expected one JSON object"})
		return false
	}
	return true
}
