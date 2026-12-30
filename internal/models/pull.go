package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jenh/7minuteinference/internal/profile"
)

// Artifact represents a single downloadable file belonging to a profile model.
type Artifact struct {
	ModelID      string
	Filename     string
	SourceURL    string
	SHA256       string
	ApproxSizeMB int
}

// Result describes the outcome of checking or downloading one Artifact.
type Result struct {
	Artifact Artifact
	DestPath string
	Bytes    int64
	SHA256   string
	Skipped  bool
	Verified bool
}

// Options controls Pull behavior.
type Options struct {
	ModelsDir     string
	Force         bool
	DryRun        bool
	OnlyID        string
	RequireSHA256 bool  // When true, refuse artifacts with empty SHA256.
	MaxBytes      int64 // Hard cap per downloaded artifact (0 = default 64 GiB).
	Client        *http.Client
	AllowHTTP     bool // Intended for tests only; production requires HTTPS.
	Progress      io.Writer
}

const defaultMaxArtifactBytes int64 = 64 * 1024 * 1024 * 1024 // 64 GiB

// CollectArtifacts flattens a profile's models and companion files into download artifacts.
func CollectArtifacts(prof profile.Profile, onlyID string) ([]Artifact, error) {
	var out []Artifact
	matched := false
	for _, m := range prof.Models {
		if onlyID != "" && m.ID != onlyID {
			continue
		}
		matched = true
		out = append(out, Artifact{
			ModelID:      m.ID,
			Filename:     m.Filename,
			SourceURL:    m.SourceURL,
			SHA256:       m.SHA256,
			ApproxSizeMB: m.ApproxSizeMB,
		})
		for _, ef := range m.ExtraFiles {
			out = append(out, Artifact{
				ModelID:      m.ID,
				Filename:     ef.Filename,
				SourceURL:    ef.SourceURL,
				SHA256:       ef.SHA256,
				ApproxSizeMB: ef.ApproxSizeMB,
			})
		}
	}
	if onlyID != "" && !matched {
		return nil, fmt.Errorf("model id %q not found in profile %q", onlyID, prof.Name)
	}
	return out, nil
}

// Check inspects which artifacts already exist in modelsDir and verifies SHA-256 when pinned.
func Check(prof profile.Profile, modelsDir string) ([]Result, error) {
	artifacts, err := CollectArtifacts(prof, "")
	if err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(artifacts))
	for _, a := range artifacts {
		dest := filepath.Join(modelsDir, a.Filename)
		res := Result{Artifact: a, DestPath: dest}
		if info, err := os.Stat(dest); err == nil && !info.IsDir() {
			res.Bytes = info.Size()
			res.Skipped = true
			if strings.TrimSpace(a.SHA256) != "" {
				sum, err := hashFile(dest)
				if err != nil {
					return nil, err
				}
				if !strings.EqualFold(sum, a.SHA256) {
					return nil, fmt.Errorf("%s checksum mismatch (got %s, want %s)", a.Filename, sum, a.SHA256)
				}
				res.SHA256 = sum
				res.Verified = true
			}
		}
		results = append(results, res)
	}
	return results, nil
}

// Pull downloads profile artifacts atomically into opts.ModelsDir.
func Pull(ctx context.Context, prof profile.Profile, opts Options) ([]Result, error) {
	if strings.TrimSpace(opts.ModelsDir) == "" {
		return nil, errors.New("modelsDir must not be empty")
	}
	artifacts, err := CollectArtifacts(prof, opts.OnlyID)
	if err != nil {
		return nil, err
	}

	if !opts.DryRun {
		if err := os.MkdirAll(opts.ModelsDir, 0o755); err != nil {
			return nil, fmt.Errorf("create models dir %s: %w", opts.ModelsDir, err)
		}
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxArtifactBytes
	}

	client := opts.Client
	if client == nil {
		client = &http.Client{
			Timeout: 0, // Large model downloads rely on ctx cancellation instead of a short fixed timeout.
			Transport: &http.Transport{
				ResponseHeaderTimeout: 30 * time.Second,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				return validateURL(req.URL.String(), opts.AllowHTTP)
			},
		}
	}

	results := make([]Result, 0, len(artifacts))
	for _, a := range artifacts {
		if err := validateURL(a.SourceURL, opts.AllowHTTP); err != nil {
			return nil, fmt.Errorf("%s (%s): %w", a.ModelID, a.Filename, err)
		}
		if err := validateFilename(a.Filename); err != nil {
			return nil, fmt.Errorf("%s: %w", a.ModelID, err)
		}
		if opts.RequireSHA256 && strings.TrimSpace(a.SHA256) == "" {
			return nil, fmt.Errorf("%s (%s): missing pinned sha256 (pin checksum in profile or pass --allow-unverified)", a.ModelID, a.Filename)
		}

		dest := filepath.Join(opts.ModelsDir, a.Filename)
		if info, err := os.Stat(dest); err == nil && !info.IsDir() && !opts.Force {
			res := Result{
				Artifact: a,
				DestPath: dest,
				Bytes:    info.Size(),
				Skipped:  true,
			}
			if a.SHA256 != "" && !opts.DryRun {
				sum, err := hashFile(dest)
				if err != nil {
					return nil, err
				}
				if !strings.EqualFold(sum, a.SHA256) {
					return nil, fmt.Errorf("%s checksum mismatch (got %s, want %s) — re-run with --force", a.Filename, sum, a.SHA256)
				}
				res.SHA256 = sum
				res.Verified = true
			}
			results = append(results, res)
			continue
		}

		if opts.DryRun {
			results = append(results, Result{Artifact: a, DestPath: dest})
			continue
		}

		res, err := downloadOne(ctx, client, a, dest, maxBytes, opts.Progress)
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	return results, nil
}

func downloadOne(ctx context.Context, client *http.Client, a Artifact, dest string, maxBytes int64, progress io.Writer) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.SourceURL, nil)
	if err != nil {
		return Result{}, fmt.Errorf("build request for %s: %w", a.Filename, err)
	}
	req.Header.Set("User-Agent", "7minuteinference-cli/0.1")

	if progress != nil {
		fmt.Fprintf(progress, "Downloading %s (~%d MB)...\n", a.Filename, a.ApproxSizeMB)
	}

	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("download %s: %w", a.Filename, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("download %s: unexpected HTTP status %s", a.Filename, resp.Status)
	}
	if resp.ContentLength > maxBytes {
		return Result{}, fmt.Errorf("download %s: Content-Length %d exceeds cap %d bytes", a.Filename, resp.ContentLength, maxBytes)
	}

	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".7mi-pull-*.part")
	if err != nil {
		return Result{}, fmt.Errorf("create temp file for %s: %w", a.Filename, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	pr := &progressWriter{
		w:     io.MultiWriter(tmp, h),
		out:   progress,
		label: a.Filename,
		total: resp.ContentLength,
	}

	n, copyErr := io.Copy(pr, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := tmp.Close()
	if n > maxBytes {
		return Result{}, fmt.Errorf("download %s exceeded cap of %d bytes", a.Filename, maxBytes)
	}
	if copyErr != nil {
		return Result{}, fmt.Errorf("write %s: %w", a.Filename, copyErr)
	}
	if closeErr != nil {
		return Result{}, fmt.Errorf("close %s: %w", a.Filename, closeErr)
	}

	sum := hex.EncodeToString(h.Sum(nil))
	verified := false
	if a.SHA256 != "" {
		if !strings.EqualFold(sum, a.SHA256) {
			return Result{}, fmt.Errorf("%s checksum mismatch: got %s, want %s", a.Filename, sum, a.SHA256)
		}
		verified = true
	}

	if err := os.Rename(tmpPath, dest); err != nil {
		return Result{}, fmt.Errorf("move %s into place: %w", a.Filename, err)
	}
	cleanup = false

	if progress != nil {
		fmt.Fprintf(progress, "Saved %s (%.1f MB, sha256=%s)\n", a.Filename, float64(n)/(1024*1024), sum)
	}

	return Result{
		Artifact: a,
		DestPath: dest,
		Bytes:    n,
		SHA256:   sum,
		Verified: verified,
	}, nil
}

type progressWriter struct {
	w       io.Writer
	out     io.Writer
	label   string
	total   int64
	written int64
	lastLog time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.written += int64(n)
	if p.out != nil && time.Since(p.lastLog) >= 2*time.Second {
		p.lastLog = time.Now()
		if p.total > 0 {
			pct := float64(p.written) * 100 / float64(p.total)
			fmt.Fprintf(p.out, "  %s: %.1f / %.1f MB (%.0f%%)\n",
				p.label, float64(p.written)/(1024*1024), float64(p.total)/(1024*1024), pct)
		} else {
			fmt.Fprintf(p.out, "  %s: %.1f MB\n", p.label, float64(p.written)/(1024*1024))
		}
	}
	return n, err
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s for hashing: %w", path, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func validateURL(raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowHTTP {
			return nil
		}
		return fmt.Errorf("refusing non-HTTPS download URL %q", raw)
	default:
		return fmt.Errorf("unsupported URL scheme %q in %q", u.Scheme, raw)
	}
}

func validateFilename(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid filename %q", name)
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("filename %q must not contain path separators", name)
	}
	return nil
}
