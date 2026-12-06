package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"wscs2/internal/game"
)

type Server struct {
	config                                                           Config
	game                                                             *game.Service
	mu                                                               sync.Mutex
	ln                                                               net.Listener
	conns                                                            map[net.Conn]struct{}
	started, closing                                                 bool
	stopped                                                          chan struct{}
	wg                                                               sync.WaitGroup
	accepted, rejected, requests, protocolErrors, logins, heartbeats atomic.Uint64
}

type Stats struct {
	ActiveConnections int    `json:"active_connections"`
	Accepted          uint64 `json:"accepted"`
	Rejected          uint64 `json:"rejected"`
	Requests          uint64 `json:"requests"`
	ProtocolErrors    uint64 `json:"protocol_errors"`
	Logins            uint64 `json:"logins"`
	Heartbeats        uint64 `json:"heartbeats"`
}

func New(config Config, games *game.Service) *Server {
	return &Server{config: config.withDefaults(), game: games, conns: make(map[net.Conn]struct{}), stopped: make(chan struct{})}
}

// Serve owns listener and can be called once. TCP is opt-in through Config.
func (s *Server) Serve(listener net.Listener) error {
	if listener == nil {
		return errors.New("realtime: nil listener")
	}
	if !s.config.Enabled {
		_ = listener.Close()
		return ErrDisabled
	}
	if err := s.config.validate(); err != nil {
		_ = listener.Close()
		return err
	}
	if !s.config.AllowRemote && !isLoopback(listener.Addr()) {
		_ = listener.Close()
		return ErrNonLoopback
	}
	s.mu.Lock()
	if s.started || s.closing {
		err := ErrServeStarted
		if s.closing {
			err = ErrServerClosed
		}
		s.mu.Unlock()
		_ = listener.Close()
		return err
	}
	s.ln, s.started = listener, true
	s.mu.Unlock()
	defer s.beginShutdown()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || s.isClosing() {
				return ErrServerClosed
			}
			return err
		}
		s.mu.Lock()
		if s.closing || len(s.conns) >= s.config.MaxConnections || (!s.config.AllowRemote && !isLoopback(conn.RemoteAddr())) {
			s.mu.Unlock()
			s.rejected.Add(1)
			_ = conn.Close()
			continue
		}
		s.conns[conn] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		s.accepted.Add(1)
		go s.serveConn(conn)
	}
}

func isLoopback(address net.Addr) bool {
	tcp, ok := address.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}

func (s *Server) isClosing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

func (s *Server) beginShutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return
	}
	s.closing = true
	if s.ln != nil {
		_ = s.ln.Close()
	}
	for conn := range s.conns {
		_ = conn.Close()
	}
	go func() {
		s.wg.Wait()
		close(s.stopped)
	}()
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.beginShutdown()
	select {
	case <-s.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	active := len(s.conns)
	s.mu.Unlock()
	return Stats{ActiveConnections: active, Accepted: s.accepted.Load(), Rejected: s.rejected.Load(),
		Requests: s.requests.Load(), ProtocolErrors: s.protocolErrors.Load(), Logins: s.logins.Load(), Heartbeats: s.heartbeats.Load()}
}

func (s *Server) write(conn net.Conn, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(s.config.WriteTimeout)); err != nil {
		return err
	}
	return WriteFrame(conn, payload, s.config.MaxFrameBytes)
}

func (s *Server) writeError(conn net.Conn, code uint32, reason string) error {
	s.protocolErrors.Add(1)
	return s.write(conn, errorResponse{Op: "s2c_error", Code: code, Reason: reason})
}
