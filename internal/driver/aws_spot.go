package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
)

const (
	// WorkerTagKey and WorkerTagValue scope IAM permissions strictly to 7mi GPU workers.
	WorkerTagKey   = "7mi-role"
	WorkerTagValue = "worker"
)

// AWSSpotConfig configures the ephemeral EC2 Spot GPU + S3 model vault driver.
type AWSSpotConfig struct {
	Region               string  `json:"region"`
	ModelBucket          string  `json:"modelBucket"`
	ModelPrefix          string  `json:"modelPrefix"`
	InstanceType         string  `json:"instanceType"`
	LaunchTemplateID     string  `json:"launchTemplateId"`
	LaunchTemplateVer    string  `json:"launchTemplateVersion,omitempty"`
	SubnetID             string  `json:"subnetId,omitempty"`
	SpotFallbackOnDemand bool    `json:"spotFallbackOnDemand"`
	BudgetStatePath      string  `json:"budgetStatePath,omitempty"`
	EstimatedHourlyUSD   float64 `json:"estimatedHourlyUSD,omitempty"`
}

// DefaultAWSSpotConfig returns safe, budget-conscious defaults (us-east-1, g6.xlarge Spot, no on-demand fallback).
func DefaultAWSSpotConfig() AWSSpotConfig {
	return AWSSpotConfig{
		Region:               "us-east-1",
		ModelPrefix:          "7mi/models",
		InstanceType:         "g6.xlarge",
		LaunchTemplateVer:    "$Default",
		SpotFallbackOnDemand: false,
		BudgetStatePath:      "aws-budget.json",
		EstimatedHourlyUSD:   0.50, // Approximate planning estimate only; actual Spot prices vary by AZ.
	}
}

// LoadAWSSpotConfig reads aws-spot.json from disk.
func LoadAWSSpotConfig(path string) (AWSSpotConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return AWSSpotConfig{}, fmt.Errorf("read aws-spot config %s: %w", path, err)
	}
	cfg := DefaultAWSSpotConfig()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return AWSSpotConfig{}, fmt.Errorf("parse aws-spot config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return AWSSpotConfig{}, err
	}
	return cfg, nil
}

// SaveAWSSpotConfig writes aws-spot.json with mode 0600.
func SaveAWSSpotConfig(path string, cfg AWSSpotConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// Validate checks required AWS Spot fields before issuing any API call.
func (c AWSSpotConfig) Validate() error {
	var errs []error
	if strings.TrimSpace(c.Region) == "" {
		errs = append(errs, errors.New("region must not be empty"))
	}
	if strings.TrimSpace(c.ModelBucket) == "" {
		errs = append(errs, errors.New("modelBucket must not be empty"))
	}
	if strings.TrimSpace(c.InstanceType) == "" {
		errs = append(errs, errors.New("instanceType must not be empty"))
	}
	if strings.TrimSpace(c.LaunchTemplateID) == "" {
		errs = append(errs, errors.New("launchTemplateId must not be empty"))
	}
	if c.EstimatedHourlyUSD < 0 {
		errs = append(errs, errors.New("estimatedHourlyUSD must be >= 0"))
	}
	return errors.Join(errs...)
}

// WorkerInstance summarizes a tagged EC2 GPU worker.
type WorkerInstance struct {
	InstanceID string
	State      string
	PublicIP   string
	PrivateIP  string
}

// EC2Client abstracts the minimal EC2 operations needed by AWSSpotDriver.
// Using an interface keeps tests 100% offline and avoids bundling a heavy SDK.
type EC2Client interface {
	FindWorkers(ctx context.Context, region string) ([]WorkerInstance, error)
	LaunchSpotWorker(ctx context.Context, cfg AWSSpotConfig, useOnDemand bool) (WorkerInstance, error)
	TerminateWorkers(ctx context.Context, region string, instanceIDs []string) error
}

// AWSSpotDriver implements Driver for ephemeral EC2 Spot GPU workers + S3 model storage.
type AWSSpotDriver struct {
	spot   AWSSpotConfig
	budget config.BudgetConfig
	ec2    EC2Client
	now    func() time.Time
}

// NewAWSSpotDriver constructs an AWSSpotDriver. If ec2 is nil, AWSCLIClient is used.
func NewAWSSpotDriver(spot AWSSpotConfig, budget config.BudgetConfig, ec2 EC2Client) (*AWSSpotDriver, error) {
	if err := spot.Validate(); err != nil {
		return nil, err
	}
	if ec2 == nil {
		ec2 = AWSCLIClient{}
	}
	if spot.BudgetStatePath == "" {
		spot.BudgetStatePath = "aws-budget.json"
	}
	return &AWSSpotDriver{
		spot:   spot,
		budget: budget,
		ec2:    ec2,
		now:    time.Now,
	}, nil
}

func (d *AWSSpotDriver) Name() string { return config.DriverAWSSpot }

func (d *AWSSpotDriver) Status(ctx context.Context) (Status, error) {
	workers, err := d.ec2.FindWorkers(ctx, d.spot.Region)
	if err != nil {
		return Status{Driver: d.Name(), State: StateUnknown}, err
	}
	if len(workers) == 0 {
		return Status{
			Driver: d.Name(),
			State:  StateStopped,
			Detail: fmt.Sprintf("no active %s=%s worker in %s (S3 vault: s3://%s/%s)", WorkerTagKey, WorkerTagValue, d.spot.Region, d.spot.ModelBucket, d.spot.ModelPrefix),
		}, nil
	}
	w := workers[0]
	state := mapEC2State(w.State)
	ip := w.PublicIP
	if ip == "" {
		ip = w.PrivateIP
	}
	endpoint := ""
	if ip != "" {
		endpoint = "http://" + ip + ":8080"
	}
	return Status{
		Driver:   d.Name(),
		State:    state,
		Endpoint: endpoint,
		Detail:   fmt.Sprintf("instance=%s state=%s type=%s region=%s", w.InstanceID, w.State, d.spot.InstanceType, d.spot.Region),
	}, nil
}

// Up enforces daily/monthly awake-hour caps before launching a single Spot GPU worker.
func (d *AWSSpotDriver) Up(ctx context.Context) error {
	now := d.now().UTC()
	st, err := LoadBudgetState(d.spot.BudgetStatePath, now)
	if err != nil {
		return err
	}
	if err := st.CanWake(d.budget, now); err != nil {
		return err
	}

	existing, err := d.ec2.FindWorkers(ctx, d.spot.Region)
	if err != nil {
		return err
	}
	for _, w := range existing {
		if w.State == "running" || w.State == "pending" {
			return nil // Already running or starting; do not launch duplicates.
		}
	}

	_, err = d.ec2.LaunchSpotWorker(ctx, d.spot, false)
	if err != nil && d.spot.SpotFallbackOnDemand {
		_, err = d.ec2.LaunchSpotWorker(ctx, d.spot, true)
	}
	if err != nil {
		return fmt.Errorf("launch aws worker: %w", err)
	}

	st.RecordStart(now)
	return st.Save(d.spot.BudgetStatePath)
}

// Down terminates all running/pending 7mi-tagged GPU workers and records awake time.
func (d *AWSSpotDriver) Down(ctx context.Context) error {
	now := d.now().UTC()
	workers, err := d.ec2.FindWorkers(ctx, d.spot.Region)
	if err != nil {
		return err
	}
	var ids []string
	for _, w := range workers {
		if w.State == "terminated" || w.State == "shutting-down" {
			continue
		}
		ids = append(ids, w.InstanceID)
	}
	if len(ids) > 0 {
		if err := d.ec2.TerminateWorkers(ctx, d.spot.Region, ids); err != nil {
			return err
		}
	}

	st, err := LoadBudgetState(d.spot.BudgetStatePath, now)
	if err != nil {
		return err
	}
	st.RecordStop(now)
	return st.Save(d.spot.BudgetStatePath)
}

// SyncBudget checks EC2 state and closes any stale local session when no
// running/pending worker exists (e.g., after idle self-termination or Spot reclamation).
func (d *AWSSpotDriver) SyncBudget(ctx context.Context) (BudgetState, bool, error) {
	now := d.now().UTC()
	st, err := LoadBudgetState(d.spot.BudgetStatePath, now)
	if err != nil {
		return BudgetState{}, false, err
	}
	if st.LastStartedAt == nil {
		return st, false, nil
	}
	workers, err := d.ec2.FindWorkers(ctx, d.spot.Region)
	if err != nil {
		return st, false, err
	}
	for _, w := range workers {
		if w.State == "running" || w.State == "pending" {
			return st, false, nil
		}
	}
	st.RecordStop(now)
	if err := st.Save(d.spot.BudgetStatePath); err != nil {
		return st, false, err
	}
	return st, true, nil
}

func mapEC2State(ec2State string) State {
	switch ec2State {
	case "pending":
		return StateStarting
	case "running":
		return StateRunning
	case "stopping", "shutting-down":
		return StateStopping
	case "stopped", "terminated":
		return StateStopped
	default:
		return StateUnknown
	}
}

// AWSCLIClient invokes the local `aws` CLI with explicit argv (zero shell, zero SDK bloat).
type AWSCLIClient struct {
	Bin string // Optional override; defaults to "aws".
}

func (c AWSCLIClient) awsBin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "aws"
}

func (c AWSCLIClient) FindWorkers(ctx context.Context, region string) ([]WorkerInstance, error) {
	args := []string{
		"ec2", "describe-instances",
		"--region", region,
		"--filters",
		"Name=tag:" + WorkerTagKey + ",Values=" + WorkerTagValue,
		"Name=instance-state-name,Values=pending,running,stopping,stopped",
		"--output", "json",
	}
	out, err := c.run(ctx, args)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Reservations []struct {
			Instances []struct {
				InstanceID string `json:"InstanceId"`
				State      struct {
					Name string `json:"Name"`
				} `json:"State"`
				PublicIPAddress  string `json:"PublicIpAddress"`
				PrivateIPAddress string `json:"PrivateIpAddress"`
			} `json:"Instances"`
		} `json:"Reservations"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("parse describe-instances output: %w", err)
	}
	var workers []WorkerInstance
	for _, r := range doc.Reservations {
		for _, inst := range r.Instances {
			workers = append(workers, WorkerInstance{
				InstanceID: inst.InstanceID,
				State:      inst.State.Name,
				PublicIP:   inst.PublicIPAddress,
				PrivateIP:  inst.PrivateIPAddress,
			})
		}
	}
	return workers, nil
}

func (c AWSCLIClient) LaunchSpotWorker(ctx context.Context, cfg AWSSpotConfig, useOnDemand bool) (WorkerInstance, error) {
	ltVer := cfg.LaunchTemplateVer
	if ltVer == "" {
		ltVer = "$Default"
	}
	args := []string{
		"ec2", "run-instances",
		"--region", cfg.Region,
		"--count", "1",
		"--instance-type", cfg.InstanceType,
		"--launch-template", fmt.Sprintf("LaunchTemplateId=%s,Version=%s", cfg.LaunchTemplateID, ltVer),
		"--tag-specifications", fmt.Sprintf("ResourceType=instance,Tags=[{Key=%s,Value=%s},{Key=Name,Value=7mi-gpu-worker}]", WorkerTagKey, WorkerTagValue),
		"--output", "json",
	}
	if cfg.SubnetID != "" {
		args = append(args, "--subnet-id", cfg.SubnetID)
	}
	if !useOnDemand {
		args = append(args, "--instance-market-options", "MarketType=spot,SpotOptions={SpotInstanceType=one-time,InstanceInterruptionBehavior=terminate}")
	}

	out, err := c.run(ctx, args)
	if err != nil {
		return WorkerInstance{}, err
	}
	var doc struct {
		Instances []struct {
			InstanceID string `json:"InstanceId"`
			State      struct {
				Name string `json:"Name"`
			} `json:"State"`
		} `json:"Instances"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || len(doc.Instances) == 0 {
		return WorkerInstance{}, fmt.Errorf("parse run-instances output: %w", err)
	}
	return WorkerInstance{
		InstanceID: doc.Instances[0].InstanceID,
		State:      doc.Instances[0].State.Name,
	}, nil
}

func (c AWSCLIClient) TerminateWorkers(ctx context.Context, region string, instanceIDs []string) error {
	args := []string{"ec2", "terminate-instances", "--region", region, "--instance-ids"}
	args = append(args, instanceIDs...)
	_, err := c.run(ctx, args)
	return err
}

func (c AWSCLIClient) run(ctx context.Context, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.awsBin(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("aws cli failed: %s", msg)
	}
	return stdout.Bytes(), nil
}
