package main

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
)

// Config holds the server's environment variables. DOCKER_HOST is not read
// here; the moby client handles it via client.FromEnv.
type Config struct {
	ListenAddr      string
	AuthToken       string
	DenyList        []string
	SelfContainerID string
	AllowedOrigins  []string
	EnableExec      bool
}

func loadConfig() (Config, error) {
	cfg := Config{ListenAddr: ":8080"}
	if v := strings.TrimSpace(os.Getenv("LISTEN_ADDR")); v != "" {
		cfg.ListenAddr = v
	}
	if raw, ok := os.LookupEnv("AUTH_TOKEN"); ok {
		cfg.AuthToken = strings.TrimSpace(raw)
		if cfg.AuthToken == "" && raw != "" {
			return Config{}, fmt.Errorf("AUTH_TOKEN is set but empty after trimming whitespace")
		}
	}
	cfg.DenyList = parseList(os.Getenv("DENY_LIST"))
	cfg.SelfContainerID = strings.TrimSpace(os.Getenv("SELF_CONTAINER_ID"))
	cfg.AllowedOrigins = parseList(os.Getenv("ALLOWED_ORIGINS"))
	if raw := strings.TrimSpace(os.Getenv("ENABLE_EXEC")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("ENABLE_EXEC %q: must be a boolean (true/false): %w", raw, err)
		}
		cfg.EnableExec = v
	}
	return cfg, nil
}

func parseList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (c Config) String() string {
	token := ""
	if c.AuthToken != "" {
		token = "<redacted>"
	}
	return fmt.Sprintf("Config{ListenAddr:%q AuthToken:%s DenyList:%v SelfContainerID:%q AllowedOrigins:%v EnableExec:%t}",
		c.ListenAddr, token, c.DenyList, c.SelfContainerID, c.AllowedOrigins, c.EnableExec)
}

func (c Config) LogValue() slog.Value {
	token := ""
	if c.AuthToken != "" {
		token = "<redacted>"
	}
	return slog.GroupValue(
		slog.String("listen_addr", c.ListenAddr),
		slog.String("auth_token", token),
		slog.Any("deny_list", c.DenyList),
		slog.String("self_container_id", c.SelfContainerID),
		slog.Any("allowed_origins", c.AllowedOrigins),
		slog.Bool("enable_exec", c.EnableExec),
	)
}

// validateBind fails closed: a non-loopback bind without AUTH_TOKEN
// would expose /mcp (root-equivalent via docker.sock) to any peer that
// can reach the port. Loopback binds may run token-free.
func (c Config) validateBind() error {
	if c.AuthToken == "" && !isLoopbackAddr(c.ListenAddr) {
		return fmt.Errorf("AUTH_TOKEN is required when LISTEN_ADDR %q is not loopback; refusing to start", c.ListenAddr)
	}
	return nil
}

// isLoopbackAddr reports whether addr binds loopback only. Wildcards and
// unparseable inputs count as non-loopback (the safe assumption for the
// fail-closed bind check).
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// healthcheckURL builds the /healthz URL to probe. Wildcard/empty hosts
// ("", 0.0.0.0, ::) are substituted with 127.0.0.1; specific hosts (an IP,
// [::1], localhost, a name) are probed as configured.
func healthcheckURL(listenAddr string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", fmt.Errorf("parse LISTEN_ADDR %q: %w", listenAddr, err)
	}
	if port == "" {
		return "", fmt.Errorf("parse LISTEN_ADDR %q: missing port", listenAddr)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}
