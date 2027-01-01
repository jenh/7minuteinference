package profile

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed profiles/*.json
var embeddedProfiles embed.FS

const (
	KindLLM       = "llm"
	KindSTT       = "stt"
	KindTTS       = "tts"
	KindEmbedding = "embedding"
)

var (
	validKinds       = []string{KindLLM, KindSTT, KindTTS, KindEmbedding}
	allowedExecutors = []string{"llama-server", "whisper-server", "7mi-piper-shim", "piper", "kokoro-fastapi", "vllm"}
)

// Profile describes a hardware-sized set of models (tiny, cpu-small, gpu-24gb).
type Profile struct {
	Name                      string      `json:"name"`
	Description               string      `json:"description"`
	MinRAMGB                  int         `json:"minRAMGB"`
	RequiresGPU               bool        `json:"requiresGPU"`
	HealthCheckTimeoutSeconds int         `json:"healthCheckTimeoutSeconds"`
	ExclusiveSwap             bool        `json:"exclusiveSwap"`
	Models                    []ModelSpec `json:"models"`
}

// ModelSpec defines one backend model managed by llama-swap.
type ModelSpec struct {
	ID            string      `json:"id"`
	Kind          string      `json:"kind"`
	Description   string      `json:"description"`
	Filename      string      `json:"filename"`
	SourceURL     string      `json:"sourceURL"`
	SHA256        string      `json:"sha256,omitempty"`
	ApproxSizeMB  int         `json:"approxSizeMB"`
	TTLSeconds    int         `json:"ttlSeconds,omitempty"`
	CheckEndpoint string      `json:"checkEndpoint"`
	CmdTemplate   string      `json:"cmdTemplate"`
	ExtraFiles    []ExtraFile `json:"extraFiles,omitempty"`
}

// ExtraFile represents a companion file (such as Piper's .onnx.json metadata).
type ExtraFile struct {
	Filename     string `json:"filename"`
	SourceURL    string `json:"sourceURL"`
	SHA256       string `json:"sha256,omitempty"`
	ApproxSizeMB int    `json:"approxSizeMB"`
}

// Load loads a profile either from a file path (if it ends in .json or contains a path separator)
// or from the embedded profiles bundled into 7mi.
func Load(nameOrPath string) (Profile, error) {
	var (
		data []byte
		err  error
	)
	if strings.HasSuffix(nameOrPath, ".json") || strings.ContainsAny(nameOrPath, `/\`) {
		data, err = os.ReadFile(nameOrPath)
		if err != nil {
			return Profile{}, fmt.Errorf("read profile file %s: %w", nameOrPath, err)
		}
	} else {
		data, err = embeddedProfiles.ReadFile("profiles/" + nameOrPath + ".json")
		if err != nil {
			avail, _ := ListEmbedded()
			return Profile{}, fmt.Errorf("unknown built-in profile %q (available: %s)", nameOrPath, strings.Join(avail, ", "))
		}
	}

	var p Profile
	if err := json.Unmarshal(data, &p); err != nil {
		return Profile{}, fmt.Errorf("parse profile %q: %w", nameOrPath, err)
	}
	if err := p.Validate(); err != nil {
		return Profile{}, fmt.Errorf("invalid profile %q: %w", nameOrPath, err)
	}
	return p, nil
}

// ListEmbedded returns the sorted names of all built-in profiles.
func ListEmbedded() ([]string, error) {
	entries, err := embeddedProfiles.ReadDir("profiles")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	slices.Sort(names)
	return names, nil
}

// TotalSizeMB returns the approximate disk footprint of all models and companion files.
func (p Profile) TotalSizeMB() int {
	total := 0
	for _, m := range p.Models {
		total += m.ApproxSizeMB
		for _, ef := range m.ExtraFiles {
			total += ef.ApproxSizeMB
		}
	}
	return total
}

// Validate checks profile structure and rejects duplicate model IDs or unsafe commands.
func (p Profile) Validate() error {
	var errs []error

	if strings.TrimSpace(p.Name) == "" {
		errs = append(errs, errors.New("name must not be empty"))
	}
	if p.HealthCheckTimeoutSeconds <= 0 {
		errs = append(errs, errors.New("healthCheckTimeoutSeconds must be > 0"))
	}
	if len(p.Models) == 0 {
		errs = append(errs, errors.New("profile must define at least one model"))
	}

	seen := make(map[string]struct{}, len(p.Models))
	for i, m := range p.Models {
		prefix := fmt.Sprintf("models[%d]", i)
		if strings.TrimSpace(m.ID) == "" {
			errs = append(errs, fmt.Errorf("%s.id must not be empty", prefix))
		} else {
			if _, dup := seen[m.ID]; dup {
				errs = append(errs, fmt.Errorf("duplicate model id %q", m.ID))
			}
			seen[m.ID] = struct{}{}
		}
		if !slices.Contains(validKinds, m.Kind) {
			errs = append(errs, fmt.Errorf("%s.kind %q invalid (valid: %s)", prefix, m.Kind, strings.Join(validKinds, ", ")))
		}
		if strings.TrimSpace(m.Filename) == "" {
			errs = append(errs, fmt.Errorf("%s.filename must not be empty", prefix))
		}
		if strings.TrimSpace(m.CmdTemplate) == "" {
			errs = append(errs, fmt.Errorf("%s.cmdTemplate must not be empty", prefix))
		} else {
			if !strings.Contains(m.CmdTemplate, "${PORT}") {
				errs = append(errs, fmt.Errorf("%s.cmdTemplate must reference ${PORT} for llama-swap", prefix))
			}
			if err := validateCmdTemplate(m.CmdTemplate); err != nil {
				errs = append(errs, fmt.Errorf("%s.cmdTemplate: %w", prefix, err))
			}
		}
		if strings.TrimSpace(m.CheckEndpoint) == "" {
			errs = append(errs, fmt.Errorf("%s.checkEndpoint must not be empty", prefix))
		}
		if m.TTLSeconds < 0 {
			errs = append(errs, fmt.Errorf("%s.ttlSeconds must be >= 0", prefix))
		}
	}

	return errors.Join(errs...)
}

// validateCmdTemplate enforces an allowlist of known inference executables and
// blocks shell chaining/substitution metacharacters (outside ${PORT} and {{MODEL_PATH}}).
func validateCmdTemplate(tmpl string) error {
	fields := strings.Fields(tmpl)
	if len(fields) == 0 {
		return errors.New("must specify an executable")
	}
	execBase := filepath.Base(fields[0])
	if !slices.Contains(allowedExecutors, execBase) {
		return fmt.Errorf("executable %q is not in allowlist (%s)", execBase, strings.Join(allowedExecutors, ", "))
	}
	scrubbed := strings.ReplaceAll(tmpl, "${PORT}", "")
	scrubbed = strings.ReplaceAll(scrubbed, "{{MODEL_PATH}}", "")
	for _, bad := range []string{";", "&&", "||", "|", "`", "$(", "\n", "\r"} {
		if strings.Contains(scrubbed, bad) {
			return fmt.Errorf("disallowed shell token %q in cmdTemplate", bad)
		}
	}
	return nil
}
