package legacy

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/transport"
)

const maxBodyBytes = 1 << 20

// Sessions is shared with bootstrap: a token identifies a server-created player.
// Client-provided uid, cuid, name and channel are never authentication claims.
type Sessions interface {
	Issue(uid uint64) (string, error)
	Validate(token string) (uint64, bool)
}

type handler struct {
	service          *game.Service
	sessions         Sessions
	schema           schema
	routes           routeTable
	prefix           string
	restartID        uint32
	replay           *replayCache
	now              func() time.Time
	tables           TableProvider
	chat             string
	lobby            string
	diagnostics      bool
	unframedRequests bool
}

// New serves only recovered protobuf game routes. Account/bootstrap JSON routes
// are handled separately. Unknown systems fail with s2c_error_code (1000).
func New(service *game.Service, sessions Sessions, baseURL string, opts ...Option) (http.Handler, error) {
	if service == nil || sessions == nil {
		return nil, errors.New("legacy: service and sessions are required")
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("legacy: base URL must be an absolute HTTP URL")
	}
	s, routes, err := loadSchema()
	if err != nil {
		return nil, err
	}
	var options options
	for _, apply := range opts {
		if apply == nil {
			return nil, errors.New("legacy: nil option")
		}
		if err := apply(&options); err != nil {
			return nil, err
		}
	}
	var entropy [4]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, err
	}
	restart := binary.BigEndian.Uint32(entropy[:]) & math.MaxInt32
	if restart == 0 {
		restart = 1
	}
	return &handler{service: service, sessions: sessions, schema: s, routes: routes,
		prefix: strings.TrimRight(u.Path, "/"), restartID: restart,
		replay: newReplayCache(), now: time.Now, tables: options.tables, chat: options.chat, lobby: options.lobby, diagnostics: options.diagnostics, unframedRequests: options.unframedRequests}, nil
}

type request struct {
	route   string
	message string
	body    protocol.Message
	head    protocol.Message
	token   string
	uid     uint64
	flow    uint32
	version string
	channel string
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if h.prefix != "" && strings.HasPrefix(path, h.prefix+"/") {
		path = strings.TrimPrefix(path, h.prefix)
	}
	route := strings.TrimPrefix(path, "/")
	spec, known := h.routes.Requests[route]
	if !known {
		http.NotFound(w, r)
		return
	}
	transport.ObserveLegacyRequest(r, "/"+route, spec.ID)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		h.diagnose(r, route, spec.Message, "body_read", data, nil)
		h.write(r, w, h.errorFrame(0, 11))
		return
	}
	payload, err := requestPayload(data, spec.ID, h.unframedRequests)
	if err != nil {
		h.diagnose(r, route, spec.Message, "envelope", data, nil)
		h.write(r, w, h.errorFrame(0, 11))
		return
	}
	body, err := protocol.Decode(payload)
	if err != nil {
		h.diagnose(r, route, spec.Message, "body_decode", payload, nil)
		h.write(r, w, h.errorFrame(0, 11))
		return
	}
	headData := body.Bytes(h.schema.number(spec.Message, "head"))
	head, err := protocol.Decode(headData)
	if err != nil {
		h.diagnose(r, route, spec.Message, "head_decode", payload, headData)
		h.write(r, w, h.errorFrame(0, 11))
		return
	}
	if err := h.schema.validate("Head", head, 0); err != nil {
		h.diagnose(r, route, spec.Message, "head_schema", payload, headData)
		h.write(r, w, h.errorFrame(0, 11))
		return
	}
	flow := head.Uint(h.schema.number("Head", "flowid"))
	if flow > math.MaxInt32 {
		h.diagnose(r, route, spec.Message, "flow_range", payload, headData)
		h.write(r, w, h.errorFrame(0, 14))
		return
	}
	transport.ObserveLegacyFlow(r, uint32(flow))
	if err := h.schema.validate(spec.Message, body, 0); err != nil {
		h.diagnose(r, route, spec.Message, "body_schema", payload, headData)
		h.write(r, w, h.errorFrame(uint32(flow), 11))
		return
	}
	req := request{route: route, message: spec.Message, body: body, head: head,
		flow: uint32(flow), token: head.String(h.schema.number("Head", "token")),
		version: head.String(h.schema.number("Head", "version")), channel: head.String(h.schema.number("Head", "channel"))}
	if len(req.token) == 0 || len(req.token) > 2048 {
		h.write(r, w, h.errorFrame(req.flow, 10001))
		return
	}
	var valid bool
	if req.uid, valid = h.sessions.Validate(req.token); !valid || req.uid == 0 {
		h.write(r, w, h.errorFrame(req.flow, 10001))
		return
	}
	if isMutation(route) {
		if req.head.Uint(h.schema.number("Head", "restart")) != uint64(h.restartID) {
			h.write(r, w, h.errorFrame(req.flow, 10041))
			return
		}
		entry, owner, accepted := h.replay.acquire(r.Context(), req.token, req.flow, route, data)
		if !accepted {
			h.write(r, w, h.errorFrame(req.flow, 14))
			return
		}
		if !owner {
			h.write(r, w, entry.Frame)
			return
		}
		frame := h.runMutation(req, entry)
		h.write(r, w, frame)
		return
	}
	h.write(r, w, h.handle(req))
}

// runMutation always resolves waiters, including when outer HTTP middleware
// recovers an unexpected panic. The panic still propagates for logging/recovery.
func (h *handler) runMutation(req request, entry *replayEntry) (frame []byte) {
	defer func() {
		if len(frame) == 0 {
			// This emergency path deliberately avoids the injected clock,
			// dynamic schema, and providers that may have caused the panic.
			// Field numbers are the recovered Tail and s2c_error_code schema.
			var tail, message protocol.Message
			tail.AddUint(1, uint64(time.Now().UnixMilli()))
			tail.AddUint(2, uint64(req.flow))
			message.AddMessage(1, tail)
			message.AddUint(2, 10017)
			frame = encodeFrame(1000, message.Marshal())
		}
		h.replay.complete(entry, frame)
	}()
	return h.handle(req)
}

func isMutation(route string) bool {
	switch route {
	case "buyCar", "selectCar", "upgradeCar", "changeName", "changeIcon", "setTutorial", "setGuideStep", "startPve", "finishPve", "turnReward":
		return true
	}
	return false
}

func (h *handler) handle(req request) []byte {
	name, response, err := h.dispatch(req)
	if err != nil {
		return h.errorFrame(req.flow, game.Code(err))
	}
	msg, err := response.result()
	if err != nil {
		return h.errorFrame(req.flow, 10017)
	}
	id, ok := h.routes.Responses[name]
	if !ok {
		return h.errorFrame(req.flow, 10017)
	}
	return encodeFrame(id, msg.Marshal())
}

func (h *handler) dispatch(req request) (string, *builder, error) {
	switch req.route {
	case "login":
		if _, err := h.service.Get(req.uid); err != nil {
			return "", nil, err
		}
		token, err := h.sessions.Issue(req.uid)
		if err != nil {
			return "", nil, err
		}
		return "s2c_login_info", h.response("s2c_login_info", req).
			u("restart_id", uint64(h.restartID)).str("token", token).u("is_new", 0), nil
	case "getTime":
		now := h.now().UTC()
		week := uint64(now.Weekday())
		if week == 0 {
			week = 7
		}
		tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		return "s2c_get_time", h.response("s2c_get_time", req).
			u("now_time", uint64(now.UnixMilli())).str("now_date", now.Format("2006-01-02")).
			u("now_week", week).u("tomorrow_time", uint64(tomorrow.UnixMilli())).u("season_type", 0), nil
	case "getResourceInfo":
		// APK OnLoad initializes AppDelegate.patchMD5 with MD5Code::cNull.
		// It is only replaced when an external data/patch.7z loads. This
		// server publishes no external asset patch, so the provided APK's
		// clean-install resource hash is the exact null MD5, not an invented
		// empty success body. All three response fields are proto2 required.
		return "s2c_get_resource_info", h.response("s2c_get_resource_info", req).
			str("info", "00000000000000000000000000000000").str("url", "").u("size", 0), nil
	case "getRoomServer":
		if h.chat == "" || h.lobby == "" {
			return "", nil, game.ErrRules
		}
		return "s2c_get_room_server", h.response("s2c_get_room_server", req).
			str("chat", h.chat).str("lobby", h.lobby).str("battle", ""), nil
	case "initCarCollect":
		provider, ok := h.tables.(EmptyCarCollectionProvider)
		if !ok || !provider.EmptyCarCollection() {
			return "", nil, game.ErrRules
		}
		if _, exists := h.tables.Lookup("car_collect"); !exists {
			return "", nil, game.ErrRules
		}
		return "s2c_init_car_collect", h.response("s2c_init_car_collect", req), nil
	case "initInvest", "initLuckyBox", "initVipGift", "initLevelGift":
		return h.initBackgroundBenefit(req)
	case "initNormalShop":
		provider, ok := h.tables.(EmptyNormalShopProvider)
		if !ok || !provider.EmptyNormalShop() {
			return "", nil, game.ErrRules
		}
		for _, name := range []string{"shop_android", "iap_android"} {
			if _, exists := h.tables.Lookup(name); !exists {
				return "", nil, game.ErrRules
			}
		}
		// The verified configuration hides every normal product and has no
		// enabled payment product. Both repeated lists are therefore empty.
		return "s2c_init_normal_shop", h.response("s2c_init_normal_shop", req), nil
	case "getChapterInfo":
		provider, ok := h.tables.(EmptyChapterRewardsProvider)
		if !ok || !provider.EmptyChapterRewards() {
			return "", nil, game.ErrRules
		}
		if _, exists := h.tables.Lookup("stage_chapter_reward"); !exists {
			return "", nil, game.ErrRules
		}
		if _, err := h.service.Get(req.uid); err != nil {
			return "", nil, err
		}
		// The local domain has no chapter-claim ledger and the verified
		// development table defines no rewards. Do not invent claim records.
		return "s2c_get_chapter_info", h.response("s2c_get_chapter_info", req), nil
	case "getTable":
		if h.tables == nil {
			return "", nil, game.ErrRules
		}
		name := req.body.String(h.schema.number(req.message, "table_name"))
		table, ok := h.tables.Lookup(name)
		if !ok {
			return "", nil, &game.Error{Code: 10003, Message: "configured table is missing"}
		}
		matched := req.body.String(h.schema.number(req.message, "md5")) == table.MD5
		h.diagnoseTable(req, table, matched)
		response := h.response("s2c_get_table", req).str("md5", table.MD5)
		field := h.schema.number("s2c_get_table", "table_info")
		// Fields 3 and 4 are both proto2 required. The unselected transport
		// receives an explicitly present empty value, never a missing field.
		if matched {
			response.str("activity_table_info", "")
			response.msg.AddBytes(field, nil)
		} else {
			response.str("activity_table_info", table.ActivityInfo)
			response.msg.AddBytes(field, table.Data)
		}
		return "s2c_get_table", response, nil
	case "getData":
		response := h.response("s2c_get_data", req)
		provider, available := h.tables.(TableCatalog)
		if !available {
			return "", nil, game.ErrRules
		}
		cached := make(map[string]string)
		for _, value := range req.body {
			if value.Number != h.schema.number(req.message, "list") {
				continue
			}
			info, err := protocol.Decode(value.Data)
			if err != nil {
				return "", nil, err
			}
			name := info.String(h.schema.number("DataInfo", "file_name"))
			cached[name] = info.String(h.schema.number("DataInfo", "file_md5"))
		}
		for _, table := range provider.ListTables() {
			// Enforce the APK's update registry here as well as in the bundled
			// directory provider. Custom catalogs must never inject activities
			// or robot tables into GetStaticTableIndex's native request queue.
			if table.ID >= 57 || table.ID == 53 {
				continue
			}
			if md5Text, exists := cached[table.Name]; exists && md5Text == table.MD5 {
				continue
			}
			response.nested("result", h.schema.build("DataInfo").str("file_name", table.Name).
				str("file_md5", table.MD5).u("file_size", table.Size))
		}
		return "s2c_get_data", response, nil
	case "getUserInfo":
		p, err := h.service.Get(req.uid)
		if err != nil {
			return "", nil, err
		}
		return "s2c_user_info", h.response("s2c_user_info", req).nested("user_info", h.userInfo(req, p)), nil
	case "getStage":
		p, err := h.service.Get(req.uid)
		if err != nil {
			return "", nil, err
		}
		response := h.response("s2c_stage_info", req)
		for _, id := range sortedStageIDs(p) {
			response.nested("stage", h.stageInfo(p, id))
		}
		return "s2c_stage_info", response, nil
	case "getFastStageInfo":
		return h.getFastStageInfo(req)
	case "getCarOwnInfo":
		return h.getCarOwnInfo(req)
	case "getStamina", "checkDiffDay":
		p, err := h.service.Get(req.uid)
		return "s2c_player_info", h.response("s2c_player_info", req).nested("player", h.playerInfo(req, p)), err
	case "buyCar", "selectCar", "upgradeCar":
		if err := h.preflight(req); err != nil {
			return "", nil, err
		}
		id := req.body.Uint(h.schema.number(req.message, "car_id"))
		if id == 0 || id > math.MaxInt32 {
			return "", nil, game.ErrCarNotFound
		}
		carID, ok := h.service.ResolveLegacyCar(uint32(id))
		if !ok {
			return "", nil, game.ErrRules
		}
		var p game.Player
		var err error
		switch req.route {
		case "buyCar":
			// The local configured currency determines price. The client never
			// supplies balances, discounts, rewards, or authoritative prices.
			// Alternate original purchase types (e.g. blueprints) are unknown;
			// do not silently charge the configured wallet for another type.
			if req.body.Uint(h.schema.number(req.message, "type")) != 0 {
				return "", nil, game.ErrRules
			}
			p, err = h.service.BuyCar(req.uid, carID)
		case "selectCar":
			p, err = h.service.SelectCar(req.uid, carID)
		case "upgradeCar":
			p, err = h.service.UpgradeCar(req.uid, carID)
		}
		if err != nil {
			return "", nil, err
		}
		if req.route == "selectCar" {
			return "s2c_player_info", h.response("s2c_player_info", req).nested("player", h.playerInfo(req, p)), nil
		}
		response := h.response("s2c_car_info", req).nested("player", h.playerInfo(req, p))
		for _, id := range sortedCarIDs(p) {
			response.nested("car_info", h.carInfo(p.ID, p.Cars[id]))
		}
		return "s2c_car_info", response, nil
	case "changeName":
		if err := h.preflight(req); err != nil {
			return "", nil, err
		}
		p, err := h.service.Rename(req.uid, req.body.String(h.schema.number(req.message, "name")))
		return "s2c_player_info", h.response("s2c_player_info", req).nested("player", h.playerInfo(req, p)), err
	case "changeIcon", "setTutorial", "setGuideStep":
		if err := h.preflight(req); err != nil {
			return "", nil, err
		}
		var p game.Player
		var err error
		switch req.route {
		case "changeIcon":
			icon := req.body.Uint(h.schema.number(req.message, "icon"))
			if icon > math.MaxInt32 {
				return "", nil, game.ErrRules
			}
			p, err = h.service.SetIcon(req.uid, uint32(icon))
		case "setTutorial":
			tid := req.body.Uint(h.schema.number(req.message, "tid"))
			if tid > math.MaxInt32 {
				return "", nil, game.ErrRules
			}
			p, err = h.service.SetTutorial(req.uid, uint32(tid))
		case "setGuideStep":
			step := req.body.Uint(h.schema.number(req.message, "step"))
			if step > math.MaxInt32 {
				return "", nil, game.ErrRules
			}
			p, err = h.service.SetGuideStep(req.uid, uint32(step))
			return "s2c_guide_step", h.response("s2c_guide_step", req).u("step", uint64(p.GuideStep)), err
		}
		return "s2c_player_info", h.response("s2c_player_info", req).nested("player", h.playerInfo(req, p)), err
	case "startPve":
		if err := h.preflight(req); err != nil {
			return "", nil, err
		}
		if req.body.Uint(h.schema.number(req.message, "is_fast")) != 0 {
			return "", nil, game.ErrRules
		}
		stageID := req.body.String(h.schema.number(req.message, "stage_id"))
		race, err := h.service.StartRace(req.uid, stageID)
		if err != nil {
			return "", nil, err
		}
		p, err := h.service.Get(req.uid)
		response := h.response("s2c_start_game", req).
			nested("player", h.playerInfo(req, p)).u("game_id", uint64(race.LegacyID))
		for _, turn := range race.TurnRewards {
			response.nested("turn_reward", h.turnRewardInfo(turn))
		}
		return "s2c_start_game", response, err
	case "finishPve":
		if err := h.preflight(req); err != nil {
			return "", nil, err
		}
		if req.body.Uint(h.schema.number(req.message, "is_fast")) != 0 {
			return "", nil, game.ErrRules
		}
		gameID := req.body.Uint(h.schema.number(req.message, "game_id"))
		duration := req.body.Uint(h.schema.number(req.message, "pass_time"))
		passed := req.body.Uint(h.schema.number(req.message, "is_pass"))
		if gameID == 0 || gameID > math.MaxInt32 || duration == 0 || duration > math.MaxInt32 || passed > 3 {
			return "", nil, game.ErrRaceInvalid
		}
		race, err := h.service.GetLegacyRace(req.uid, uint32(gameID))
		if err != nil || race.StageID != req.body.String(h.schema.number(req.message, "stage_id")) {
			return "", nil, game.ErrRaceInvalid
		}
		// The APK uploads 0 for failure or 1..3 stars, not a boolean. Keep
		// exact star/duration replay validation inside the payout transaction.
		result, err := h.service.FinishLegacyRaceStars(req.uid, race.Ticket, uint32(duration), uint32(passed))
		if err != nil {
			return "", nil, err
		}
		return "s2c_finish_game", h.response("s2c_finish_game", req).
			nested("player", h.playerInfo(req, result.Player)).nested("stage", h.stageInfo(result.Player, race.StageID)).
			u("has_street_battle", 0), nil
	case "turnReward":
		return h.turnReward(req)
	default:
		// In particular, getTable cannot be reconstructed from model assets.
		// Returning a fabricated/empty economic table would falsely claim success.
		return "", nil, game.ErrRules
	}
}

func (h *handler) response(name string, req request) *builder {
	return h.schema.build(name).nested("tail", h.schema.build("Tail").
		u("time", uint64(h.now().UnixMilli())).u("flowid", uint64(req.flow)))
}

func (h *handler) errorFrame(flow uint32, code int) []byte {
	b := h.response("s2c_error_code", request{flow: flow}).u("code", uint64(code))
	msg, err := b.result()
	if err != nil {
		// New validates embedded schema; an invalid error schema is a build
		// defect rather than a request-specific condition.
		panic(fmt.Sprintf("legacy: cannot encode error: %v", err))
	}
	return encodeFrame(1000, msg.Marshal())
}

func encodeFrame(id uint32, payload []byte) []byte {
	frame := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(frame, uint32(len(payload)))
	binary.BigEndian.PutUint32(frame[4:], id)
	return append(frame, payload...)
}

func requestPayload(data []byte, requestID uint32, allowUnframed bool) ([]byte, error) {
	// The bounded APK envelope always starts with zero (payload < 1 MiB).
	// This also prevents malformed framed data from entering a raw fallback.
	if len(data) >= 8 && binary.BigEndian.Uint32(data[:4]) == uint32(len(data)-8) {
		if binary.BigEndian.Uint32(data[4:8]) != requestID {
			return nil, protocol.ErrMalformed
		}
		return data[8:], nil
	}
	if allowUnframed && len(data) > 0 && data[0] != 0 {
		return data, nil
	}
	return nil, protocol.ErrMalformed
}

func (h *handler) write(r *http.Request, w http.ResponseWriter, frame []byte) {
	if transport.AccessObserved(r) && len(frame) >= 8 {
		messageID, errorCode := binary.BigEndian.Uint32(frame[4:8]), uint32(0)
		if messageID == 1000 {
			if message, err := protocol.Decode(frame[8:]); err == nil {
				errorCode = uint32(message.Uint(2))
			}
		}
		transport.ObserveLegacyResponse(r, messageID, errorCode)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(frame)
}
