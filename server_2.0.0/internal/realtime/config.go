// Package realtime serves the APK's length-prefixed JSON TCP channel.
package realtime

import (
	"errors"
	"time"
)

var (
	ErrDisabled     = errors.New("realtime: TCP compatibility is disabled")
	ErrServerClosed = errors.New("realtime: server closed")
	ErrServeStarted = errors.New("realtime: Serve has already been called")
	ErrNonLoopback  = errors.New("realtime: remote connections are disabled")
)

type Config struct {
	Enabled                  bool
	AllowRemote              bool
	MaxFrameBytes            uint32
	MaxConnections           int
	MaxRequestsPerSecond     int
	MaxRequestsPerConnection uint64
	LoginTimeout             time.Duration
	ReadTimeout              time.Duration
	WriteTimeout             time.Duration
	WorldChannel             uint32
}

func (c Config) withDefaults() Config {
	if c.MaxFrameBytes == 0 {
		c.MaxFrameBytes = 64 << 10
	}
	if c.MaxConnections == 0 {
		c.MaxConnections = 1024
	}
	if c.MaxRequestsPerSecond == 0 {
		c.MaxRequestsPerSecond = 60
	}
	if c.MaxRequestsPerConnection == 0 {
		c.MaxRequestsPerConnection = 100000
	}
	if c.LoginTimeout == 0 {
		c.LoginTimeout = 10 * time.Second
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = 30 * time.Second
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = 5 * time.Second
	}
	if c.WorldChannel == 0 {
		c.WorldChannel = 1
	}
	return c
}

func (c Config) validate() error {
	if c.MaxFrameBytes > 16<<20 || c.MaxConnections < 1 || c.MaxRequestsPerSecond < 1 ||
		c.LoginTimeout < 0 || c.ReadTimeout < 0 || c.WriteTimeout < 0 {
		return errors.New("realtime: invalid connection limits")
	}
	return nil
}
