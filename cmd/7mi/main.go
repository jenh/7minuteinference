package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/keys"
	"github.com/jenh/7minuteinference/internal/llamaswap"
	"github.com/jenh/7minuteinference/internal/models"
	"github.com/jenh/7minuteinference/internal/profile"
	"github.com/jenh/7minuteinference/internal/tools"
)

const version = "0.4.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "7mi: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return nil
	}

	switch args[0] {
	case "init":
		return cmdInit(args[1:])
	case "up":
		return cmdUp(args[1:])
	case "validate":
		return cmdValidate(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "models":
		return cmdModels(args[1:])
	case "keys":
		return cmdKeys(args[1:])
	case "tools":
		return cmdTools(args[1:])
	case "aws":
		return cmdAWS(args[1:])
	case "render":
		return cmdRender(args[1:])
	case "version":
		fmt.Printf("7mi %s\n", version)
		return nil
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage() {
	fmt.Println(`7mi — Seven Minute Inference CLI

Usage:
  7mi <command> [flags]

Commands:
  init       Create a default privacy-first 7mi.json config file
  up         Run backend (llama-swap or llama-server) + 7mi-gate together
  validate   Validate 7mi.json and profile settings (with privacy checks)
  doctor     Check local runtime binaries required for live inference
  models     Inspect, check, or download profile models (list | check | pull)
  keys       Manage hashed per-friend API keys (add | list | revoke)
  tools      Inspect, approve, or deny pending tool calls (pending | approve | deny)
  aws        Manage AWS Spot GPU worker & budget caps (init | status | up | down | budget)
  render     Generate llama-swap.yaml from 7mi.json and the active profile
  version    Print version information`)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	outPath := fs.String("config", "7mi.json", "path to write configuration")
	profileName := fs.String("profile", "tiny", "hardware profile name or path")
	driver := fs.String("driver", config.DriverLocal, "lifecycle driver (local, ssh, aws-spot)")
	force := fs.Bool("force", false, "overwrite existing config file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if !*force {
		if _, err := os.Stat(*outPath); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", *outPath)
		}
	}

	cfg := config.Default()
	cfg.Profile = *profileName
	cfg.Driver = *driver

	if _, err := profile.Load(cfg.Profile); err != nil {
		return err
	}
	if err := config.Save(*outPath, cfg); err != nil {
		return err
	}

	fmt.Printf("Wrote %s (driver=%s, profile=%s, logging.mode=%s, logPrompts=%t)\n",
		*outPath, cfg.Driver, cfg.Profile, cfg.Logging.Mode, cfg.Logging.LogPrompts)
	return nil
}

func cmdValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	prof, err := profile.Load(cfg.Profile)
	if err != nil {
		return err
	}

	fmt.Printf("OK: %s valid (driver=%s, profile=%s, models=%d, ~%d MB)\n",
		*cfgPath, cfg.Driver, prof.Name, len(prof.Models), prof.TotalSizeMB())
	fmt.Printf("Privacy posture: mode=%s, logPrompts=%t, ipMode=%s, llamaSwap=%s (loopback)\n",
		cfg.Logging.Mode, cfg.Logging.LogPrompts, cfg.Logging.IPMode, cfg.LlamaSwapListen)
	printWarnings(cfg)
	return nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json (optional)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	type tool struct {
		name string
		role string
	}
	tools := []tool{
		{name: "llama-swap", role: "multi-backend router / idle TTL proxy"},
		{name: "llama-server", role: "LLM inference (llama.cpp)"},
		{name: "whisper-server", role: "STT transcription (whisper.cpp)"},
		{name: "piper", role: "CPU text-to-speech engine"},
		{name: "7mi-piper-shim", role: "OpenAI /v1/audio/speech wrapper (build: go build ./cmd/7mi-piper-shim)"},
	}

	fmt.Println("Runtime binaries:")
	missing := 0
	for _, t := range tools {
		path, err := lookBinary(t.name)
		if err != nil {
			missing++
			fmt.Printf("  [missing] %-16s — %s\n", t.name, t.role)
			continue
		}
		fmt.Printf("  [ok]      %-16s — %s\n", t.name, path)
	}

	// Check Docker availability & daemon status (needed for Compose / SearXNG).
	fmt.Println("\nDocker:")
	if dockerPath, err := exec.LookPath("docker"); err != nil {
		if runtime.GOOS == "darwin" {
			fmt.Println("  [missing] docker — install with: brew install --cask docker")
		} else {
			fmt.Println("  [missing] docker — install guide: https://docs.docker.com/engine/install/")
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		infoErr := exec.CommandContext(ctx, dockerPath, "info").Run()
		cancel()
		if infoErr != nil {
			hint := "sudo systemctl enable --now docker"
			if runtime.GOOS == "darwin" {
				hint = "open -a Docker"
			}
			fmt.Printf("  [stopped] docker daemon not running (%s) — start with: %s\n", dockerPath, hint)
		} else {
			fmt.Printf("  [ok]      docker daemon running (%s)\n", dockerPath)
		}
	}

	if _, err := os.Stat(*cfgPath); err == nil {
		cfg, loadErr := config.Load(*cfgPath)
		if loadErr != nil {
			fmt.Printf("\nConfig (%s): ERROR — %v\n", *cfgPath, loadErr)
		} else if valErr := cfg.Validate(); valErr != nil {
			fmt.Printf("\nConfig (%s): INVALID — %v\n", *cfgPath, valErr)
		} else {
			fmt.Printf("\nConfig (%s): OK (profile=%s, modelsDir=%s, mode=%s)\n",
				*cfgPath, cfg.Profile, cfg.ModelsDir, cfg.Logging.Mode)
			if cfg.Tools.SearchProvider == config.SearchProviderSearXNG && cfg.Tools.SearXNGURL != "" {
				checkSearXNGReachable(cfg.Tools.SearXNGURL)
			}
			printWarnings(cfg)
		}
	} else {
		fmt.Printf("\nConfig (%s): not found (run `7mi init` to create one)\n", *cfgPath)
	}

	if missing > 0 {
		fmt.Printf("\nNote: %d runtime binary/binaries not found in PATH or ./bin (expected before installing optional voice/router tools).\n", missing)
	}
	return nil
}

// lookBinary checks PATH first, then ./bin/<name> so fresh local builds are detected cleanly.
func lookBinary(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	local := "./bin/" + name
	if info, err := os.Stat(local); err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0 {
		return local, nil
	}
	return "", exec.ErrNotFound
}

func checkSearXNGReachable(rawURL string) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		fmt.Printf("  [error]   searxng URL invalid: %q\n", rawURL)
		return
	}
	host := u.Host
	if u.Port() == "" {
		if u.Scheme == "https" {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	conn, err := net.DialTimeout("tcp", host, 1*time.Second)
	if err != nil {
		fmt.Printf("  [stopped] searxng unreachable at %s — start with: ./scripts/searxng-up.sh\n", rawURL)
		return
	}
	_ = conn.Close()
	fmt.Printf("  [ok]      searxng reachable at %s\n", rawURL)
}

func cmdModels(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "list":
			return cmdModelsList(args[1:])
		case "check":
			return cmdModelsCheck(args[1:])
		case "pull":
			return cmdModelsPull(args[1:])
		default:
			return fmt.Errorf("unknown models subcommand %q (valid: list, check, pull)", args[0])
		}
	}
	return cmdModelsList(args)
}

func cmdModelsList(args []string) error {
	fs := flag.NewFlagSet("models list", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	profileOverride := fs.String("profile", "", "override profile name or path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	profName := *profileOverride
	if profName == "" {
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			return err
		}
		profName = cfg.Profile
	}
	prof, err := profile.Load(profName)
	if err != nil {
		return err
	}

	fmt.Printf("Profile: %s — %s\n", prof.Name, prof.Description)
	fmt.Printf("%-12s %-6s %8s  %s\n", "ID", "KIND", "SIZE", "FILE")
	fmt.Println(strings.Repeat("-", 68))
	for _, m := range prof.Models {
		sizeMB := m.ApproxSizeMB
		for _, ef := range m.ExtraFiles {
			sizeMB += ef.ApproxSizeMB
		}
		fmt.Printf("%-12s %-6s %6d MB  %s\n", m.ID, m.Kind, sizeMB, m.Filename)
	}
	fmt.Println(strings.Repeat("-", 68))
	fmt.Printf("Total approximate footprint: ~%d MB (min RAM: %d GB, GPU required: %t)\n",
		prof.TotalSizeMB(), prof.MinRAMGB, prof.RequiresGPU)
	return nil
}

func cmdModelsCheck(args []string) error {
	fs := flag.NewFlagSet("models check", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	profileOverride := fs.String("profile", "", "override profile name or path")
	dirOverride := fs.String("dir", "", "override modelsDir")
	if err := fs.Parse(args); err != nil {
		return err
	}

	prof, modelsDir, err := loadProfileAndDir(*cfgPath, *profileOverride, *dirOverride)
	if err != nil {
		return err
	}
	results, err := models.Check(prof, modelsDir)
	if err != nil {
		return err
	}

	fmt.Printf("Checking profile %q in %s:\n", prof.Name, modelsDir)
	missing, missingUnpinned := 0, 0
	for _, r := range results {
		if r.Skipped {
			tag := "[ok]      "
			if r.Verified {
				tag = "[verified]"
			}
			fmt.Printf("  %s %-10s %7.1f MB  %s\n", tag, r.Artifact.ModelID, float64(r.Bytes)/(1024*1024), r.Artifact.Filename)
		} else {
			missing++
			if strings.TrimSpace(r.Artifact.SHA256) == "" {
				missingUnpinned++
			}
			fmt.Printf("  [missing]  %-10s ~%5d MB  %s\n", r.Artifact.ModelID, r.Artifact.ApproxSizeMB, r.Artifact.Filename)
		}
	}
	if missing > 0 {
		if missingUnpinned > 0 {
			fmt.Printf("\n%d file(s) missing (%d without a pinned sha256 yet).\n", missing, missingUnpinned)
			fmt.Println("  Verified download: `7mi models pull --only chat-tiny` (when pinned)")
			fmt.Println("  All missing files: `7mi models pull --allow-unverified`")
		} else {
			fmt.Printf("\n%d file(s) missing. Run `7mi models pull` (or `--dry-run` first) to download.\n", missing)
		}
	}
	return nil
}

func cmdModelsPull(args []string) error {
	fs := flag.NewFlagSet("models pull", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	profileOverride := fs.String("profile", "", "override profile name or path")
	dirOverride := fs.String("dir", "", "override modelsDir")
	onlyID := fs.String("only", "", "download only a single model ID")
	dryRun := fs.Bool("dry-run", false, "show what would be downloaded without writing files")
	force := fs.Bool("force", false, "re-download files even if they already exist")
	allowUnverified := fs.Bool("allow-unverified", false, "allow downloading artifacts without a pinned sha256 checksum")
	if err := fs.Parse(args); err != nil {
		return err
	}

	prof, modelsDir, err := loadProfileAndDir(*cfgPath, *profileOverride, *dirOverride)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *allowUnverified && !*dryRun {
		fmt.Fprintln(os.Stderr, "WARN: --allow-unverified enabled; record printed sha256 values into your profile manifest to pin integrity")
	}

	results, err := models.Pull(ctx, prof, models.Options{
		ModelsDir:     modelsDir,
		OnlyID:        *onlyID,
		DryRun:        *dryRun,
		Force:         *force,
		RequireSHA256: !*allowUnverified && !*dryRun,
		Progress:      os.Stdout,
	})
	if err != nil {
		return err
	}

	if *dryRun {
		fmt.Printf("Dry run for profile %q -> %s:\n", prof.Name, modelsDir)
		totalMB := 0
		for _, r := range results {
			if r.Skipped {
				fmt.Printf("  [skip] %s (already present)\n", r.Artifact.Filename)
				continue
			}
			totalMB += r.Artifact.ApproxSizeMB
			fmt.Printf("  [get]  %s (~%d MB) <- %s\n", r.Artifact.Filename, r.Artifact.ApproxSizeMB, r.Artifact.SourceURL)
		}
		fmt.Printf("Estimated download: ~%d MB\n", totalMB)
		return nil
	}

	downloaded, skipped := 0, 0
	for _, r := range results {
		if r.Skipped {
			skipped++
		} else {
			downloaded++
		}
	}
	fmt.Printf("Done: %d downloaded, %d already present in %s\n", downloaded, skipped, modelsDir)
	return nil
}

func loadProfileAndDir(cfgPath, profileOverride, dirOverride string) (profile.Profile, string, error) {
	profName := profileOverride
	modelsDir := dirOverride
	if profName == "" || modelsDir == "" {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return profile.Profile{}, "", err
		}
		if profName == "" {
			profName = cfg.Profile
		}
		if modelsDir == "" {
			modelsDir = cfg.ModelsDir
		}
	}
	prof, err := profile.Load(profName)
	if err != nil {
		return profile.Profile{}, "", err
	}
	return prof, modelsDir, nil
}

func cmdRender(args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	outPath := fs.String("o", "llama-swap.yaml", "output path (use - for stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	prof, err := profile.Load(cfg.Profile)
	if err != nil {
		return err
	}
	rendered, err := llamaswap.Render(cfg, prof)
	if err != nil {
		return err
	}
	printWarnings(cfg)

	if *outPath == "-" {
		_, err = os.Stdout.WriteString(rendered)
		return err
	}
	if err := os.WriteFile(*outPath, []byte(rendered), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", *outPath, err)
	}
	fmt.Printf("Wrote %s (profile=%s, models=%d, apiKeyEnv=%s)\n",
		*outPath, prof.Name, len(prof.Models), cfg.APIKeyEnv)
	return nil
}

func cmdKeys(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return cmdKeysList(args)
	}
	switch args[0] {
	case "add":
		return cmdKeysAdd(args[1:])
	case "list":
		return cmdKeysList(args[1:])
	case "revoke":
		return cmdKeysRevoke(args[1:])
	default:
		return fmt.Errorf("unknown keys subcommand %q (valid: add, list, revoke)", args[0])
	}
}

func cmdKeysAdd(args []string) error {
	fs := flag.NewFlagSet("keys add", flag.ContinueOnError)
	keysPath := fs.String("keys", "keys.json", "path to keys.json store")
	label := fs.String("label", "", "friend or app label (required)")
	ratePerMin := fs.Int("rate-per-min", 0, "max requests per minute (0 = unlimited)")
	tokensPerHour := fs.Int64("tokens-per-hour", 0, "max tokens per hour (0 = config default)")
	modelsCSV := fs.String("models", "", "comma-separated allowed model IDs (empty = all)")
	toolApproval := fs.String("tool-approval", "", "per-key tool policy (ask, deny, auto; empty = inherit config)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var allowed []string
	if strings.TrimSpace(*modelsCSV) != "" {
		for _, part := range strings.Split(*modelsCSV, ",") {
			if id := strings.TrimSpace(part); id != "" {
				allowed = append(allowed, id)
			}
		}
	}

	store, err := keys.Load(*keysPath)
	if err != nil {
		return err
	}
	rec, plaintext, err := store.Create(keys.CreateOptions{
		Label:         *label,
		RatePerMin:    *ratePerMin,
		TokensPerHour: *tokensPerHour,
		AllowedModels: allowed,
		ToolApproval:  *toolApproval,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Created key %s for %q (saved hashed in %s)\n", rec.ID, rec.Label, *keysPath)
	fmt.Printf("\n  %s\n\n", plaintext)
	fmt.Println("Save this token now — only its SHA-256 hash is stored and it cannot be shown again.")
	return nil
}

func cmdKeysList(args []string) error {
	fs := flag.NewFlagSet("keys list", flag.ContinueOnError)
	keysPath := fs.String("keys", "keys.json", "path to keys.json store")
	showAll := fs.Bool("all", false, "include revoked keys")
	if err := fs.Parse(args); err != nil {
		return err
	}

	store, err := keys.Load(*keysPath)
	if err != nil {
		return err
	}
	records := store.List()
	if len(records) == 0 {
		fmt.Printf("No keys in %s. Create one with `7mi keys add --label <name>`.\n", *keysPath)
		return nil
	}

	fmt.Printf("%-10s %-14s %-8s %8s %10s  %s\n", "ID", "LABEL", "STATUS", "REQ/MIN", "TOK/HR", "MODELS")
	fmt.Println(strings.Repeat("-", 72))
	for _, r := range records {
		status := "active"
		if r.RevokedAt != nil {
			if !*showAll {
				continue
			}
			status = "revoked"
		}
		modelsCol := "*"
		if len(r.AllowedModels) > 0 {
			modelsCol = strings.Join(r.AllowedModels, ",")
		}
		fmt.Printf("%-10s %-14s %-8s %8d %10d  %s\n",
			r.ID, r.Label, status, r.RatePerMin, r.TokensPerHour, modelsCol)
	}
	return nil
}

func cmdKeysRevoke(args []string) error {
	fs := flag.NewFlagSet("keys revoke", flag.ContinueOnError)
	keysPath := fs.String("keys", "keys.json", "path to keys.json store")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: 7mi keys revoke [--keys keys.json] <key-id>")
	}

	store, err := keys.Load(*keysPath)
	if err != nil {
		return err
	}
	rec, err := store.Revoke(fs.Arg(0))
	if err != nil {
		return err
	}
	fmt.Printf("Revoked key %s (%q) in %s\n", rec.ID, rec.Label, *keysPath)
	return nil
}

func cmdTools(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return cmdToolsPending(args)
	}
	switch args[0] {
	case "pending":
		return cmdToolsPending(args[1:])
	case "approve":
		return cmdToolsDecide("approve", args[1:])
	case "deny":
		return cmdToolsDecide("deny", args[1:])
	default:
		return fmt.Errorf("unknown tools subcommand %q (valid: pending, approve, deny)", args[0])
	}
}

func cmdToolsPending(args []string) error {
	fs := flag.NewFlagSet("tools pending", flag.ContinueOnError)
	baseURL := fs.String("url", "http://127.0.0.1:8080", "base URL of 7mi-gate")
	tokenEnv := fs.String("token-env", "SEVENMI_API_KEY", "env var holding your 7mi API key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := os.Getenv(*tokenEnv)
	if token == "" {
		return fmt.Errorf("set %s to your 7mi API key (never pass secrets on the command line)", *tokenEnv)
	}

	var resp struct {
		Approvals []tools.PendingApproval `json:"approvals"`
	}
	if err := doGateJSON(http.MethodGet, strings.TrimRight(*baseURL, "/")+"/v1/tools/approvals", token, &resp); err != nil {
		return err
	}
	if len(resp.Approvals) == 0 {
		fmt.Println("No pending tool approvals.")
		return nil
	}
	for _, ap := range resp.Approvals {
		payload, _ := json.Marshal(ap.ExactPayload)
		fmt.Printf("%s  tool=%s  dest=%s  expires=%s\n  payload: %s\n",
			ap.ID, ap.ToolName, ap.Destination, ap.ExpiresAt.Format(time.RFC3339), string(payload))
	}
	return nil
}

func cmdToolsDecide(action string, args []string) error {
	fs := flag.NewFlagSet("tools "+action, flag.ContinueOnError)
	baseURL := fs.String("url", "http://127.0.0.1:8080", "base URL of 7mi-gate")
	tokenEnv := fs.String("token-env", "SEVENMI_API_KEY", "env var holding your 7mi API key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: 7mi tools %s [--url http://127.0.0.1:8080] <approval-id>", action)
	}
	token := os.Getenv(*tokenEnv)
	if token == "" {
		return fmt.Errorf("set %s to your 7mi API key (never pass secrets on the command line)", *tokenEnv)
	}

	id := fs.Arg(0)
	endpoint := strings.TrimRight(*baseURL, "/") + "/v1/tools/approvals/" + id + "/" + action
	var ap tools.PendingApproval
	if err := doGateJSON(http.MethodPost, endpoint, token, &ap); err != nil {
		return err
	}
	fmt.Printf("%s: status=%s tool=%s dest=%s\n", ap.ID, ap.Status, ap.ToolName, ap.Destination)
	if len(ap.References) > 0 {
		fmt.Println("\nReferences:")
		for i, ref := range ap.References {
			fmt.Printf("  [%d] %s\n      %s\n", i+1, ref.Title, ref.URL)
			if ref.Snippet != "" {
				fmt.Printf("      %s\n", ref.Snippet)
			}
		}
	}
	if ap.Error != "" {
		fmt.Printf("Error: %s\n", ap.Error)
	}
	return nil
}

func doGateJSON(method, endpoint, token string, out any) error {
	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest(method, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("gate returned HTTP %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, out)
}

func printWarnings(cfg config.Config) {
	for _, w := range cfg.Warnings() {
		fmt.Fprintf(os.Stderr, "WARN: %s\n", w)
	}
}
