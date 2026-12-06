package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	HTTPAddr               string `json:"http_addr"`
	TCPAddr                string `json:"tcp_addr"`
	TCPPublicAddr          string `json:"tcp_public_addr"`
	PublicURL              string `json:"public_url"`
	DataFile               string `json:"data_file"`
	RulesFile              string `json:"rules_file"`
	TablesDir              string `json:"tables_dir"`
	MaxBodyBytes           int64  `json:"max_body_bytes"`
	MaxConcurrent          int    `json:"max_concurrent"`
	SessionHours           int    `json:"session_hours"`
	LegacyGuest            bool   `json:"legacy_guest"`
	AccessLog              bool   `json:"access_log"`
	AllowRemoteDevelopment bool   `json:"allow_remote_development"`
	Root                   string `json:"-"`
}

func Load(root, path string) (Config, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return Config{}, err
	}
	if blockedVolume(root) {
		return Config{}, errors.New("工程工作目录不能位于 C 盘")
	}
	path, err = Within(root, path)
	if err != nil {
		return Config{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	c := Config{Root: root, HTTPAddr: "127.0.0.1:30003", PublicURL: "http://127.0.0.1:30003", DataFile: "runtime/data/wscs2.db", MaxBodyBytes: 1 << 20, MaxConcurrent: 512, SessionHours: 168}
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(&c); err != nil {
		return c, err
	}
	var extra any
	if err = d.Decode(&extra); err != io.EOF {
		return c, errors.New("configuration must contain one JSON object")
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 16<<20 || c.MaxConcurrent < 1 || c.MaxConcurrent > 100000 || c.SessionHours < 1 || c.SessionHours > 8760 {
		return c, errors.New("invalid resource/session limits")
	}
	host, httpPort, err := net.SplitHostPort(c.HTTPAddr)
	if err != nil {
		return c, err
	}
	if !validPort(httpPort) {
		return c, errors.New("http_addr requires a numeric port in 1..65535")
	}
	ip := net.ParseIP(host)
	if !c.AllowRemoteDevelopment && (ip == nil || !ip.IsLoopback()) {
		return c, errors.New("远程开发监听需要显式 allow_remote_development=true")
	}
	if c.TCPAddr != "" {
		tcpHost, tcpPort, e := net.SplitHostPort(c.TCPAddr)
		if e != nil {
			return c, e
		}
		if !validPort(tcpPort) {
			return c, errors.New("tcp_addr requires a numeric port in 1..65535")
		}
		tcpIP := net.ParseIP(tcpHost)
		if !c.AllowRemoteDevelopment && (tcpIP == nil || !tcpIP.IsLoopback()) {
			return c, errors.New("远程 TCP 开发监听需要显式 allow_remote_development=true")
		}
		publicHost, publicPort, e := net.SplitHostPort(c.TCPPublicAddr)
		port, portErr := strconv.ParseUint(publicPort, 10, 16)
		publicIP := net.ParseIP(publicHost)
		if e != nil || publicIP == nil || publicIP.To4() == nil || strings.Contains(publicHost, ":") || publicIP.IsUnspecified() || publicIP.IsMulticast() || portErr != nil || port == 0 {
			return c, errors.New("启用 TCP 时必须提供 tcp_public_addr IPv4:port（端口 1..65535）")
		}
	} else if c.TCPPublicAddr != "" {
		return c, errors.New("tcp_public_addr requires a TCP listener")
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return c, errors.New("invalid public_url")
	}
	c.PublicURL = strings.TrimSuffix(c.PublicURL, "/")
	c.DataFile, err = Within(root, c.DataFile)
	if err != nil {
		return c, err
	}
	if c.RulesFile != "" {
		c.RulesFile, err = Within(root, c.RulesFile)
		if err != nil {
			return c, err
		}
	}
	if c.TablesDir != "" {
		c.TablesDir, err = Within(root, c.TablesDir)
	}
	return c, err
}

func validPort(value string) bool {
	port, err := strconv.ParseUint(value, 10, 16)
	return err == nil && port != 0
}

// Within prevents runtime files from escaping the game's workspace.
func Within(root, path string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(filepath.Clean(root), filepath.Clean(resolvedRoot)) {
		return "", errors.New("game workspace cannot cross symbolic links or junctions")
	}
	// Check root ancestors as well: Windows junctions can appear as directories
	// rather than ModeSymlink, and may be above the selected game directory.
	for ancestor := root; ; ancestor = filepath.Dir(ancestor) {
		info, e := os.Lstat(ancestor)
		if e != nil {
			return "", e
		}
		if isLink(info) {
			return "", errors.New("game workspace cannot cross reparse points")
		}
		if parent := filepath.Dir(ancestor); parent == ancestor {
			break
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || blockedVolume(abs) {
		return "", fmt.Errorf("path escapes this game's workspace: %s", path)
	}
	// Lstat each existing component, including dangling links. A missing link
	// target is not evidence that a path component itself is absent.
	probe := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		probe = filepath.Join(probe, part)
		info, e := os.Lstat(probe)
		if os.IsNotExist(e) {
			break
		}
		if e != nil {
			return "", e
		}
		if isLink(info) {
			return "", errors.New("game data paths cannot contain symbolic links or junctions")
		}
	}
	return abs, nil
}

func blockedVolume(path string) bool {
	original := filepath.VolumeName(path)
	volume := strings.TrimPrefix(original, `\\?\`)
	isLocalDrive := len(volume) == 2 && volume[1] == ':'
	return strings.EqualFold(volume, "C:") || (strings.HasPrefix(original, `\\`) && !isLocalDrive)
}
