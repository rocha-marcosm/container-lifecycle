package main

import (
	"log/slog"
	"strings"
	"testing"
)

func TestLoadConfigDefaults(t *testing.T) {
	t.Setenv("LISTEN_ADDR", "")
	t.Setenv("AUTH_TOKEN", "")
	t.Setenv("DENY_LIST", "")
	t.Setenv("SELF_CONTAINER_ID", "")
	t.Setenv("ALLOWED_ORIGINS", "")
	t.Setenv("ENABLE_EXEC", "")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q, want :8080", cfg.ListenAddr)
	}
	if cfg.EnableExec {
		t.Error("EnableExec = true, want default false")
	}
	if cfg.AuthToken != "" || cfg.SelfContainerID != "" {
		t.Errorf("token/self = %q/%q, want empty", cfg.AuthToken, cfg.SelfContainerID)
	}
	if len(cfg.DenyList) != 0 || len(cfg.AllowedOrigins) != 0 {
		t.Errorf("lists = %v/%v, want empty", cfg.DenyList, cfg.AllowedOrigins)
	}
}

func TestLoadConfigListsTrimmed(t *testing.T) {
	t.Setenv("LISTEN_ADDR", " 127.0.0.1:9090 ")
	t.Setenv("AUTH_TOKEN", "  secret  ")
	t.Setenv("DENY_LIST", " alpha , ,beta ,")
	t.Setenv("SELF_CONTAINER_ID", " abc123 ")
	t.Setenv("ALLOWED_ORIGINS", " http://a.example , https://b.example:8443 ")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != "127.0.0.1:9090" {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.AuthToken != "secret" {
		t.Errorf("AuthToken = %q, want trimmed secret", cfg.AuthToken)
	}
	if cfg.SelfContainerID != "abc123" {
		t.Errorf("SelfContainerID = %q", cfg.SelfContainerID)
	}
	if got := strings.Join(cfg.DenyList, ","); got != "alpha,beta" {
		t.Errorf("DenyList = %q", got)
	}
	if got := strings.Join(cfg.AllowedOrigins, ","); got != "http://a.example,https://b.example:8443" {
		t.Errorf("AllowedOrigins = %q", got)
	}
}

func TestLoadConfigWhitespaceTokenRejected(t *testing.T) {
	t.Setenv("AUTH_TOKEN", "   ")
	if _, err := loadConfig(); err == nil {
		t.Fatal("whitespace-only AUTH_TOKEN: want error, got nil")
	}
}

func TestLoadConfigEnableExec(t *testing.T) {
	t.Setenv("ENABLE_EXEC", "true")
	cfg, err := loadConfig()
	if err != nil || !cfg.EnableExec {
		t.Fatalf("ENABLE_EXEC=true: cfg=%+v err=%v", cfg, err)
	}

	t.Setenv("ENABLE_EXEC", "false")
	cfg, err = loadConfig()
	if err != nil || cfg.EnableExec {
		t.Fatalf("ENABLE_EXEC=false: cfg=%+v err=%v", cfg, err)
	}

	t.Setenv("ENABLE_EXEC", "ture")
	if _, err := loadConfig(); err == nil {
		t.Fatal("ENABLE_EXEC=ture: want error, got nil")
	}
}

func TestConfigRedactsToken(t *testing.T) {
	cfg := Config{ListenAddr: ":8080", AuthToken: "super-secret-value"}
	for name, s := range map[string]string{
		"String":   cfg.String(),
		"LogValue": cfg.LogValue().String(),
	} {
		if strings.Contains(s, "super-secret-value") {
			t.Errorf("%s leaked token: %s", name, s)
		}
	}
	// slog path: formatting the value must not leak either.
	var b strings.Builder
	h := slog.NewTextHandler(&b, nil)
	slog.New(h).Info("cfg", slog.Any("config", cfg))
	if strings.Contains(b.String(), "super-secret-value") {
		t.Errorf("slog output leaked token: %s", b.String())
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		":8080":                false,
		"0.0.0.0:8080":         false,
		"[::]:8080":            false,
		"127.0.0.1:8080":       true,
		"localhost:8080":       true,
		"[::1]:8080":           true,
		"192.168.1.5:8080":     false,
		"docker-host.lan:8080": false,
		"bogus":                false,
	} {
		if got := isLoopbackAddr(addr); got != want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestHealthcheckURL(t *testing.T) {
	for addr, want := range map[string]string{
		":8080":             "http://127.0.0.1:8080/healthz",
		"0.0.0.0:8080":      "http://127.0.0.1:8080/healthz",
		"[::]:9090":         "http://127.0.0.1:9090/healthz",
		"127.0.0.1:18080":   "http://127.0.0.1:18080/healthz",
		"192.168.1.5:8080":  "http://192.168.1.5:8080/healthz",
		"[::1]:8080":        "http://[::1]:8080/healthz",
		"localhost:8080":    "http://localhost:8080/healthz",
		"docker-host.lan:9": "http://docker-host.lan:9/healthz",
	} {
		got, err := healthcheckURL(addr)
		if err != nil {
			t.Errorf("healthcheckURL(%q): %v", addr, err)
			continue
		}
		if got != want {
			t.Errorf("healthcheckURL(%q) = %q, want %q", addr, got, want)
		}
	}
	if _, err := healthcheckURL("noport"); err == nil {
		t.Error("healthcheckURL(noport): want error")
	}
}

func TestValidateBind(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"wildcard no token", Config{ListenAddr: ":8080"}, false},
		{"0.0.0.0 no token", Config{ListenAddr: "0.0.0.0:8080"}, false},
		{"lan ip no token", Config{ListenAddr: "192.168.1.5:8080"}, false},
		{"hostname no token", Config{ListenAddr: "docker-host.lan:8080"}, false},
		{"loopback ip no token", Config{ListenAddr: "127.0.0.1:8080"}, true},
		{"localhost no token", Config{ListenAddr: "localhost:8080"}, true},
		{"ipv6 loopback no token", Config{ListenAddr: "[::1]:8080"}, true},
		{"wildcard with token", Config{ListenAddr: ":8080", AuthToken: "secret"}, true},
		{"lan ip with token", Config{ListenAddr: "192.168.1.5:8080", AuthToken: "secret"}, true},
	}
	for _, tc := range cases {
		err := tc.cfg.validateBind()
		if tc.ok && err != nil {
			t.Errorf("%s: validateBind() = %v, want ok", tc.name, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "AUTH_TOKEN")) {
			t.Errorf("%s: validateBind() = %v, want AUTH_TOKEN error", tc.name, err)
		}
	}
}
