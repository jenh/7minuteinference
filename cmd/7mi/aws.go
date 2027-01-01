package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/driver"
)

func cmdAWS(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: 7mi aws <init|status|up|down|budget> [flags]")
	}
	switch args[0] {
	case "init":
		return cmdAWSInit(args[1:])
	case "status":
		return cmdAWSStatus(args[1:])
	case "up":
		return cmdAWSUp(args[1:])
	case "down":
		return cmdAWSDown(args[1:])
	case "budget":
		return cmdAWSBudget(args[1:])
	default:
		return fmt.Errorf("unknown aws subcommand %q (valid: init, status, up, down, budget)", args[0])
	}
}

func cmdAWSInit(args []string) error {
	fs := flag.NewFlagSet("aws init", flag.ContinueOnError)
	outPath := fs.String("spot-config", "aws-spot.json", "path to write aws-spot.json")
	region := fs.String("region", "us-east-1", "AWS region")
	bucket := fs.String("bucket", "", "S3 bucket storing models (required)")
	prefix := fs.String("prefix", "7mi/models", "S3 key prefix for models")
	instanceType := fs.String("instance-type", "g6.xlarge", "EC2 Spot GPU instance type")
	ltID := fs.String("launch-template", "", "EC2 launch template ID (required)")
	force := fs.Bool("force", false, "overwrite existing aws-spot.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*force {
		if _, err := os.Stat(*outPath); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", *outPath)
		}
	}

	cfg := driver.DefaultAWSSpotConfig()
	cfg.Region = *region
	cfg.ModelBucket = *bucket
	cfg.ModelPrefix = *prefix
	cfg.InstanceType = *instanceType
	cfg.LaunchTemplateID = *ltID
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := driver.SaveAWSSpotConfig(*outPath, cfg); err != nil {
		return err
	}
	fmt.Printf("Wrote %s (region=%s, type=%s, vault=s3://%s/%s, onDemandFallback=%t)\n",
		*outPath, cfg.Region, cfg.InstanceType, cfg.ModelBucket, cfg.ModelPrefix, cfg.SpotFallbackOnDemand)
	return nil
}

func loadAWSDriver(cfgPath, spotPath string) (*driver.AWSSpotDriver, driver.AWSSpotConfig, config.Config, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, driver.AWSSpotConfig{}, config.Config{}, err
	}
	spot, err := driver.LoadAWSSpotConfig(spotPath)
	if err != nil {
		return nil, driver.AWSSpotConfig{}, config.Config{}, err
	}
	drv, err := driver.NewAWSSpotDriver(spot, cfg.Budget, nil)
	if err != nil {
		return nil, driver.AWSSpotConfig{}, config.Config{}, err
	}
	return drv, spot, cfg, nil
}

func cmdAWSStatus(args []string) error {
	fs := flag.NewFlagSet("aws status", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	spotPath := fs.String("spot-config", "aws-spot.json", "path to aws-spot.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	drv, _, _, err := loadAWSDriver(*cfgPath, *spotPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := drv.Status(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("driver=%s state=%s\n", st.Driver, st.State)
	if st.Endpoint != "" {
		fmt.Printf("endpoint=%s\n", st.Endpoint)
	}
	if st.Detail != "" {
		fmt.Printf("detail=%s\n", st.Detail)
	}
	return nil
}

func cmdAWSUp(args []string) error {
	fs := flag.NewFlagSet("aws up", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	spotPath := fs.String("spot-config", "aws-spot.json", "path to aws-spot.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	drv, spot, _, err := loadAWSDriver(*cfgPath, *spotPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := drv.Up(ctx); err != nil {
		return err
	}
	fmt.Printf("AWS Spot worker launch requested (%s in %s). Run `7mi aws status` to track IP/state.\n",
		spot.InstanceType, spot.Region)
	return nil
}

func cmdAWSDown(args []string) error {
	fs := flag.NewFlagSet("aws down", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	spotPath := fs.String("spot-config", "aws-spot.json", "path to aws-spot.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	drv, _, _, err := loadAWSDriver(*cfgPath, *spotPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := drv.Down(ctx); err != nil {
		return err
	}
	fmt.Println("Terminated any active 7mi AWS worker(s) and updated awake-hour budget state.")
	return nil
}

func cmdAWSBudget(args []string) error {
	fs := flag.NewFlagSet("aws budget", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	spotPath := fs.String("spot-config", "aws-spot.json", "path to aws-spot.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	statePath := "aws-budget.json"
	hourly := 0.50
	if spot, err := driver.LoadAWSSpotConfig(*spotPath); err == nil {
		if spot.BudgetStatePath != "" {
			statePath = spot.BudgetStatePath
		}
		if spot.EstimatedHourlyUSD > 0 {
			hourly = spot.EstimatedHourlyUSD
		}
		if drv, dErr := driver.NewAWSSpotDriver(spot, cfg.Budget, nil); dErr == nil {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			if _, closed, sErr := drv.SyncBudget(ctx); sErr == nil && closed {
				fmt.Println("Note: closed stale active session (no running worker found in EC2).")
			}
			stop()
		}
	}
	now := time.Now().UTC()
	st, err := driver.LoadBudgetState(statePath, now)
	if err != nil {
		return err
	}
	daily, monthly := st.EffectiveUsage(now)
	fmt.Printf("Budget state (%s, UTC):\n", statePath)
	fmt.Printf("  Day (%s):   %.2fh / %.2fh cap  (~$%.2f est)\n", st.DayKey, daily, cfg.Budget.MaxDailyAwakeHours, daily*hourly)
	fmt.Printf("  Month (%s): %.2fh / %.2fh cap  (~$%.2f est)\n", st.MonthKey, monthly, cfg.Budget.MaxMonthlyAwakeHours, monthly*hourly)
	fmt.Printf("  Idle auto-stop: %d min | Active session: %t\n", cfg.Budget.IdleStopMinutes, st.LastStartedAt != nil)
	if err := st.CanWake(cfg.Budget, now); err != nil {
		fmt.Printf("  Wake status: BLOCKED (%v)\n", err)
	} else {
		fmt.Println("  Wake status: OK")
	}
	return nil
}
