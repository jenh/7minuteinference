package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
)

const (
	DriverLocal   = "local"
	DriverSSH     = "ssh"
	DriverAWSSpot = "aws-spot"

	LogModeProd  = "prod"
	LogModeDebug = "debug"

	IPModeMasked = "masked"
	IPModeHashed = "hashed"
	IPModeFull   = "full"

	LogFormatJSON = "json"
	LogFormatText = "text"

	ToolApprovalAsk  = "ask"
	ToolApprovalDeny = "deny"
	ToolApprovalAuto = "auto"

	SearchProviderNone    = ""
	SearchProviderSearXNG = "searxng"
	SearchProviderBrave   = "brave"
)

var (
	validDrivers         = []string{DriverLocal, DriverSSH, DriverAWSSpot}
	validLogModes        = []string{LogModeProd, LogModeDebug}
	validIPModes         = []string{IPModeMasked, IPModeHashed, IPModeFull}
	validLogFormats      = []string{LogFormatJSON, LogFormatText}
	validToolApprovals   = []string{ToolApprovalAsk, ToolApprovalDeny, ToolApprovalAuto}
	validSearchProviders = []string{SearchProviderNone, SearchProviderSearXNG, SearchProviderBrave}
)

// Config holds the user-managed 7mi.json settings.
type Config struct {
	Version          int           `json:"version"`
	Driver           string        `json:"driver"`
	Profile          string        `json:"profile"`
	ModelsDir        string        `json:"modelsDir"`
	GateListen       string        `json:"gateListen"`
	LlamaSwapListen  string        `json:"llamaSwapListen"`
	TrustedProxies   []string      `json:"trustedProxies,omitempty"`
	GlobalTTLSeconds int           `json:"globalTTLSeconds"`
	APIKeyEnv        string        `json:"apiKeyEnv"`
	Logging          LoggingConfig `json:"logging"`
	Budget           BudgetConfig  `json:"budget"`
	Tools            ToolsConfig   `json:"tools"`
}

// ToolsConfig controls tool-call approval and outbound web search providers.
type ToolsConfig struct {
	ToolApproval       string `json:"toolApproval"`
	ApprovalTTLSeconds int    `json:"approvalTTLSeconds"`
	SearchProvider     string `json:"searchProvider"`
	SearXNGURL         string `json:"searxngURL,omitempty"`
	BraveAPIKeyEnv     string `json:"braveAPIKeyEnv,omitempty"`
	MaxSearchResults   int    `json:"maxSearchResults"`
}

// LoggingConfig enforces privacy-first logging by default.
// In LogModeProd, prompt, response, and audio content are never logged.
type LoggingConfig struct {
	Mode                string      `json:"mode"`
	Format              string      `json:"format"`
	IPMode              string      `json:"ipMode"`
	LogPrompts          bool        `json:"logPrompts"`
	AllowDebugPublic    bool        `json:"allowDebugPublic"`
	AllowInsecurePublic bool        `json:"allowInsecurePublic,omitempty"`
	AlertWebhookEnv     string      `json:"alertWebhookEnv,omitempty"`
	Alerts              AlertConfig `json:"alerts"`
}

// AlertConfig defines thresholds for security and spend anomaly notifications.
type AlertConfig struct {
	InvalidKeyBurstCount    int   `json:"invalidKeyBurstCount"`
	InvalidKeyWindowSeconds int   `json:"invalidKeyWindowSeconds"`
	TokensPerHourPerKey     int64 `json:"tokensPerHourPerKey"`
	DailyBudgetPercents     []int `json:"dailyBudgetPercents"`
	AlertOnNewIP            bool  `json:"alertOnNewIP"`
}

// BudgetConfig defines hard safety caps for wake-on-request deployments.
type BudgetConfig struct {
	IdleStopMinutes      int     `json:"idleStopMinutes"`
	MaxDailyAwakeHours   float64 `json:"maxDailyAwakeHours"`
	MaxMonthlyAwakeHours float64 `json:"maxMonthlyAwakeHours"`
}

// Default returns a safe, privacy-first, tiny-profile starting configuration.
func Default() Config {
	return Config{
		Version:          1,
		Driver:           DriverLocal,
		Profile:          "tiny",
		ModelsDir:        "./models",
		GateListen:       "127.0.0.1:8080",
		LlamaSwapListen:  "127.0.0.1:9090",
		GlobalTTLSeconds: 300,
		APIKeyEnv:        "LLAMA_SWAP_API_KEY",
		Logging: LoggingConfig{
			Mode:             LogModeProd,
			Format:           LogFormatJSON,
			IPMode:           IPModeMasked,
			LogPrompts:       false,
			AllowDebugPublic: false,
			AlertWebhookEnv:  "SEVENMI_ALERT_WEBHOOK",
			Alerts: AlertConfig{
				InvalidKeyBurstCount:    5,
				InvalidKeyWindowSeconds: 60,
				TokensPerHourPerKey:     100000,
				DailyBudgetPercents:     []int{50, 80, 100},
				AlertOnNewIP:            true,
			},
		},
		Budget: BudgetConfig{
			IdleStopMinutes:      15,
			MaxDailyAwakeHours:   4,
			MaxMonthlyAwakeHours: 40,
		},
		Tools: ToolsConfig{
			ToolApproval:       ToolApprovalAsk,
			ApprovalTTLSeconds: 120,
			SearchProvider:     SearchProviderNone,
			BraveAPIKeyEnv:     "SEVENMI_BRAVE_API_KEY",
			MaxSearchResults:   5,
		},
	}
}

// Load reads and validates a 7mi.json file from disk.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}

	cfg := Default()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// Save writes the configuration as indented JSON with restrictive permissions.
func Save(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

// Validate returns an error for invalid settings and rejects unsafe privacy configurations.
func (c Config) Validate() error {
	var errs []error

	if c.Version != 1 {
		errs = append(errs, fmt.Errorf("unsupported config version %d (expected 1)", c.Version))
	}
	if !slices.Contains(validDrivers, c.Driver) {
		errs = append(errs, fmt.Errorf("invalid driver %q (valid: %s)", c.Driver, strings.Join(validDrivers, ", ")))
	}
	if strings.TrimSpace(c.Profile) == "" {
		errs = append(errs, errors.New("profile must not be empty"))
	}
	if strings.TrimSpace(c.ModelsDir) == "" {
		errs = append(errs, errors.New("modelsDir must not be empty"))
	}
	if err := validateAddr("gateListen", c.GateListen); err != nil {
		errs = append(errs, err)
	}
	if err := validateAddr("llamaSwapListen", c.LlamaSwapListen); err != nil {
		errs = append(errs, err)
	}
	if c.GlobalTTLSeconds < 0 {
		errs = append(errs, errors.New("globalTTLSeconds must be >= 0"))
	}
	if strings.TrimSpace(c.APIKeyEnv) == "" {
		errs = append(errs, errors.New("apiKeyEnv must not be empty"))
	}
	if !slices.Contains(validLogModes, c.Logging.Mode) {
		errs = append(errs, fmt.Errorf("invalid logging.mode %q (valid: %s)", c.Logging.Mode, strings.Join(validLogModes, ", ")))
	}
	if !slices.Contains(validLogFormats, c.Logging.Format) {
		errs = append(errs, fmt.Errorf("invalid logging.format %q (valid: %s)", c.Logging.Format, strings.Join(validLogFormats, ", ")))
	}
	if !slices.Contains(validIPModes, c.Logging.IPMode) {
		errs = append(errs, fmt.Errorf("invalid logging.ipMode %q (valid: %s)", c.Logging.IPMode, strings.Join(validIPModes, ", ")))
	}

	// Hard privacy invariant: logPrompts is strictly rejected in prod and requires
	// explicit double opt-in (debug + allowDebugPublic) anywhere else.
	if c.Logging.Mode == LogModeProd && c.Logging.LogPrompts {
		errs = append(errs, errors.New("logging.logPrompts cannot be enabled when logging.mode is \"prod\""))
	} else if c.Logging.LogPrompts && !c.Logging.AllowDebugPublic {
		errs = append(errs, errors.New("logging.logPrompts requires logging.allowDebugPublic=true (and note: 7mi-gate never logs prompt content)"))
	}
	if c.Logging.Mode == LogModeDebug && !isLoopbackAddr(c.GateListen) && !c.Logging.AllowDebugPublic {
		errs = append(errs, errors.New("logging.mode \"debug\" on a non-loopback gateListen requires logging.allowDebugPublic=true"))
	}
	if !isLoopbackAddr(c.GateListen) && !c.Logging.AllowInsecurePublic {
		errs = append(errs, errors.New("non-loopback gateListen serves plaintext HTTP; keep on loopback behind Caddy/SSH tunnel or set logging.allowInsecurePublic=true (e.g., private VPN interface only)"))
	}
	if !isLoopbackAddr(c.LlamaSwapListen) {
		errs = append(errs, errors.New("llamaSwapListen must bind to a loopback address so all traffic passes through 7mi-gate"))
	}
	for _, p := range c.TrustedProxies {
		if strings.TrimSpace(p) == "" {
			errs = append(errs, errors.New("trustedProxies entries must not be empty"))
		} else if !isValidIPOrCIDR(p) {
			errs = append(errs, fmt.Errorf("trustedProxies entry %q must be an IP or CIDR", p))
		}
	}

	if c.Logging.Alerts.InvalidKeyBurstCount < 0 {
		errs = append(errs, errors.New("logging.alerts.invalidKeyBurstCount must be >= 0"))
	}
	if c.Logging.Alerts.InvalidKeyWindowSeconds < 0 {
		errs = append(errs, errors.New("logging.alerts.invalidKeyWindowSeconds must be >= 0"))
	}
	if c.Logging.Alerts.TokensPerHourPerKey < 0 {
		errs = append(errs, errors.New("logging.alerts.tokensPerHourPerKey must be >= 0"))
	}
	for _, p := range c.Logging.Alerts.DailyBudgetPercents {
		if p <= 0 || p > 100 {
			errs = append(errs, fmt.Errorf("logging.alerts.dailyBudgetPercents entry %d must be between 1 and 100", p))
		}
	}

	if c.Budget.IdleStopMinutes < 0 {
		errs = append(errs, errors.New("budget.idleStopMinutes must be >= 0"))
	}
	if c.Budget.MaxDailyAwakeHours < 0 {
		errs = append(errs, errors.New("budget.maxDailyAwakeHours must be >= 0"))
	}
	if c.Budget.MaxMonthlyAwakeHours < 0 {
		errs = append(errs, errors.New("budget.maxMonthlyAwakeHours must be >= 0"))
	}
	if !slices.Contains(validToolApprovals, c.Tools.ToolApproval) {
		errs = append(errs, fmt.Errorf("invalid tools.toolApproval %q (valid: %s)", c.Tools.ToolApproval, strings.Join(validToolApprovals, ", ")))
	}
	if c.Tools.ApprovalTTLSeconds < 0 {
		errs = append(errs, errors.New("tools.approvalTTLSeconds must be >= 0"))
	}
	if !slices.Contains(validSearchProviders, c.Tools.SearchProvider) {
		errs = append(errs, fmt.Errorf("invalid tools.searchProvider %q (valid: searxng, brave, or empty)", c.Tools.SearchProvider))
	}
	if c.Tools.SearchProvider == SearchProviderSearXNG {
		u, err := url.Parse(c.Tools.SearXNGURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, errors.New("tools.searxngURL must be a valid http(s) URL when searchProvider is \"searxng\""))
		} else if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
			errs = append(errs, errors.New("tools.searxngURL must use https for non-loopback hosts"))
		}
	}
	if c.Tools.MaxSearchResults < 1 || c.Tools.MaxSearchResults > 20 {
		errs = append(errs, errors.New("tools.maxSearchResults must be between 1 and 20"))
	}

	return errors.Join(errs...)
}

// Warnings returns non-fatal security or privacy advisories for the current config.
func (c Config) Warnings() []string {
	var out []string
	if c.Logging.Mode == LogModeDebug {
		out = append(out, "logging.mode is \"debug\" — use only for temporary local troubleshooting")
	}
	if c.Logging.LogPrompts {
		out = append(out, "logging.logPrompts is enabled — 7mi-gate ignores it by design, but keep false to avoid future surprises")
	}
	for _, tp := range c.TrustedProxies {
		if _, ipNet, err := net.ParseCIDR(tp); err == nil {
			ones, bits := ipNet.Mask.Size()
			if (bits == 32 && ones < 8) || (bits == 128 && ones < 16) {
				out = append(out, fmt.Sprintf("trustedProxies entry %q is overly broad — narrow it to your proxy IP or subnet", tp))
			}
		}
	}
	if c.Logging.IPMode == IPModeFull {
		out = append(out, "logging.ipMode is \"full\" — consider \"masked\" or \"hashed\" for stronger client privacy")
	}
	if !isLoopbackAddr(c.GateListen) && c.Logging.AllowInsecurePublic {
		out = append(out, "gateListen is non-loopback with allowInsecurePublic=true — ensure it is bound strictly to a private VPN (WireGuard/Tailscale) or behind TLS")
	}
	if c.Driver == DriverAWSSpot && c.Budget.IdleStopMinutes == 0 {
		out = append(out, "budget.idleStopMinutes is 0 on aws-spot — GPU worker will not auto-stop when idle")
	}
	return out
}

func validateAddr(field, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q must be host:port: %w", field, addr, err)
	}
	if strings.TrimSpace(port) == "" {
		return fmt.Errorf("%s %q must include a port", field, addr)
	}
	if host == "" {
		return nil // wildcard bind like ":8080" is allowed for gateListen only
	}
	return nil
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	return isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isValidIPOrCIDR(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(s)
	return err == nil
}
