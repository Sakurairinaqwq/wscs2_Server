package legacy

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

type options struct {
	tables           TableProvider
	chat             string
	lobby            string
	diagnostics      bool
	unframedRequests bool
}

type Option func(*options) error

// WithDiagnostics enables bounded structural metadata for rejected protobuf
// requests. It never logs payload bytes, scalar/string values or credentials.
// Validation and the bytes returned to the client are unchanged.
func WithDiagnostics(enabled bool) Option {
	return func(options *options) error { options.diagnostics = enabled; return nil }
}

// WithUnframedRequests enables development-only naked protobuf requests. The
// original APK uses an 8-byte big-endian envelope, required by default. A framed
// request with an invalid ID or length is rejected even when this option is set.
func WithUnframedRequests(enabled bool) Option {
	return func(options *options) error { options.unframedRequests = enabled; return nil }
}

func WithTableProvider(provider TableProvider) Option {
	return func(options *options) error { options.tables = provider; return nil }
}

// WithRoomServers advertises the real TCP listeners supplied by server startup.
// This option performs syntax validation only; the owner must bind the listeners
// before advertising them. Empty addresses disable room-server publication.
func WithRoomServers(chat, lobby string) Option {
	return func(options *options) error {
		if chat == "" && lobby == "" {
			return nil
		}
		for _, address := range []string{chat, lobby} {
			host, port, err := net.SplitHostPort(address)
			if err != nil || host == "" || strings.TrimSpace(address) != address || strings.ContainsAny(address, "/\\?#") {
				return fmt.Errorf("legacy: invalid room-server IPv4:port %q", address)
			}
			ip := net.ParseIP(host)
			// Address::FromString in this APK splits on the first ':' and
			// requires four dot-separated address parts. Hostnames, IPv6,
			// and IPv4-mapped IPv6 cannot be consumed by that parser.
			if ip == nil || ip.To4() == nil || strings.Contains(host, ":") || ip.IsUnspecified() || ip.IsMulticast() {
				return fmt.Errorf("legacy: room server requires a unicast IPv4 literal: %q", address)
			}
			number, err := strconv.ParseUint(port, 10, 16)
			if err != nil || number == 0 {
				return fmt.Errorf("legacy: invalid room-server port %q", address)
			}
		}
		options.chat, options.lobby = chat, lobby
		return nil
	}
}

func WithRoomServer(address string) Option { return WithRoomServers(address, address) }
