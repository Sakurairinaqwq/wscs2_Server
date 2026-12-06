package realtime

import (
	"errors"
	"io"
	"net"
	"time"
)

func (s *Server) serveConn(conn net.Conn) {
	defer func() {
		_ = conn.Close()
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		s.wg.Done()
	}()
	loginDeadline := time.Now().Add(s.config.LoginTimeout)
	window := time.Now()
	var authenticated bool
	var windowRequests int
	var totalRequests uint64
	for {
		deadline := loginDeadline
		if authenticated {
			deadline = time.Now().Add(s.config.ReadTimeout)
		}
		if err := conn.SetReadDeadline(deadline); err != nil {
			return
		}
		payload, err := ReadFrame(conn, s.config.MaxFrameBytes)
		if err != nil {
			if errors.Is(err, ErrFrameSize) {
				_ = s.writeError(conn, 10017, "invalid frame size")
			} else if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.protocolErrors.Add(1)
			}
			return
		}
		now := time.Now()
		if now.Sub(window) >= time.Second {
			window, windowRequests = now, 0
		}
		windowRequests++
		totalRequests++
		s.requests.Add(1)
		if windowRequests > s.config.MaxRequestsPerSecond || totalRequests > s.config.MaxRequestsPerConnection {
			_ = s.writeError(conn, 10017, "request limit exceeded")
			return
		}
		op, err := decodeOperation(payload)
		if err != nil {
			_ = s.writeError(conn, 10017, err.Error())
			return
		}
		switch op {
		case "login":
			if authenticated {
				_ = s.writeError(conn, 10001, "connection already logged in")
				return
			}
			uid, err := decodeLogin(payload)
			if err != nil || s.game == nil {
				_ = s.writeError(conn, 10001, "invalid login")
				return
			}
			if _, err := s.game.Get(uid); err != nil {
				_ = s.writeError(conn, 10001, "unknown player")
				return
			}
			if err := s.write(conn, loginResponse{Op: "s2c_login", Channel: s.config.WorldChannel}); err != nil {
				return
			}
			authenticated = true
			s.logins.Add(1)
		case "heartbeat":
			if !authenticated {
				_ = s.writeError(conn, 10001, "login required")
				return
			}
			s.heartbeats.Add(1)
		default:
			if err := s.writeError(conn, 10017, "unsupported TCP operation: "+op); err != nil {
				return
			}
		}
	}
}
