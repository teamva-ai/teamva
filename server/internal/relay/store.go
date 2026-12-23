package relay

import (
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	KeepSecretSentinel = "__TEAMVA_KEEP_SECRET__"
	InternalHeader     = "X-Teamva-Relay-Internal"
)

type Config struct {
	Enabled    bool   `json:"enabled"`
	RelayURL   string `json:"relay_url"`
	TunnelID   string `json:"tunnel_id"`
	HostToken  string `json:"host_token,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}

type PublicStatus struct {
	Enabled       bool   `json:"enabled"`
	Connected     bool   `json:"connected"`
	RelayURL      string `json:"relay_url"`
	TunnelID      string `json:"tunnel_id"`
	HostTokenSet  bool   `json:"host_token_set"`
	PassphraseSet bool   `json:"passphrase_set"`
	ActiveClients int    `json:"active_clients"`
	LastError     string `json:"last_error,omitempty"`
}

func (c Config) Validate() error {
	rawURL := strings.TrimSpace(c.RelayURL)
	if !c.Enabled && rawURL == "" && strings.TrimSpace(c.TunnelID) == "" {
		return nil
	}
	if rawURL != "" || c.Enabled {
		if rawURL == "" || strings.ContainsAny(rawURL, " \t\r\n\x00") {
			return errors.New("relay_url must be a valid http://, https://, ws://, or wss:// URL")
		}
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https" && parsed.Scheme != "ws" && parsed.Scheme != "wss") {
			return errors.New("relay_url must use http://, https://, ws://, or wss:// scheme")
		}
		if parsed.User != nil {
			return errors.New("relay_url must not contain user credentials")
		}
		if parsed.Fragment != "" {
			return errors.New("relay_url must not contain a URL fragment")
		}
		hostname := parsed.Hostname()
		if hostname == "" {
			return errors.New("relay_url must include a non-empty host")
		}
		if portStr := parsed.Port(); portStr != "" {
			port, err := strconv.Atoi(portStr)
			if err != nil || port < 1 || port > 65535 {
				return errors.New("relay_url contains an invalid port")
			}
		} else if strings.Contains(parsed.Host, ":") && !strings.HasSuffix(parsed.Host, "]") {
			if _, portPart, splitErr := net.SplitHostPort(parsed.Host); splitErr != nil || portPart == "" {
				return errors.New("relay_url contains an invalid host:port")
			}
		}
	}
	tid := strings.TrimSpace(c.TunnelID)
	if tid != "" || c.Enabled {
		if len(tid) < 4 || len(tid) > 64 {
			return errors.New("tunnel_id must be between 4 and 64 characters")
		}
		for i := 0; i < len(tid); i++ {
			b := tid[i]
			ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
			if !ok {
				return errors.New("tunnel_id may contain only ASCII letters, digits, '-' and '_'")
			}
		}
	}
	if !c.Enabled {
		return nil
	}
	if len(strings.TrimSpace(c.Passphrase)) < 8 {
		return errors.New("passphrase must be at least 8 characters")
	}
	return nil
}

func LoadConfig(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		return Config{}, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
