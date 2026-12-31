package config

import (
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/reportclock"
)

// Reset only the inherited alternative selected in this document. The ordinary
// KnownFields decoder still validates the entire document afterwards, including
// unknown fields. YAML's own decoder handles aliases, merges and duplicate keys.
func resetScanSchedules(document *yaml.Node, target any) error {
	var (
		watching *Reconcile
		hashing  *Hash
	)

	switch settings := target.(type) {
	case *Config:
		watching, hashing = &settings.Watch.Reconcile, &settings.Integrity.Hash
	case *Repository:
		watching, hashing = &settings.Watch.Reconcile, &settings.Integrity.Hash
	default:
		return nil
	}

	var fields struct {
		Watch struct {
			Reconcile map[string]any `yaml:"reconcile"`
		} `yaml:"watch"`
		Integrity struct {
			Hash map[string]any `yaml:"hash"`
		} `yaml:"integrity"`
	}

	err := document.Load(&fields, yaml.WithV3Defaults())
	if err != nil {
		return fault.Wrap("read scan schedule selection", err)
	}

	err = resetScanChoice(fields.Watch.Reconcile, "interval", "schedule", &watching.Interval, &watching.Schedule)
	if err != nil {
		return err
	}

	return resetScanChoice(fields.Integrity.Hash, "full_scan_interval", "full_scan_schedule",
		&hashing.FullScanInterval, &hashing.FullScanSchedule)
}

func resetScanChoice(
	fields map[string]any,
	intervalKey, scheduleKey string,
	interval *time.Duration,
	schedule *string,
) error {
	intervalValue, hasInterval := fields[intervalKey]
	scheduleValue, hasSchedule := fields[scheduleKey]

	switch {
	case hasInterval && hasSchedule:
		return fault.New(intervalKey + " and " + scheduleKey + " are mutually exclusive")
	case hasInterval && intervalValue == nil:
		return fault.New(intervalKey + " must not be null")
	case hasSchedule && scheduleValue == nil:
		return fault.New(scheduleKey + " must not be null")
	case hasInterval:
		*schedule = ""
	case hasSchedule:
		*interval = 0
	}

	return nil
}

func validateScanSchedule(interval time.Duration, expression, zone string) error {
	if expression == "" {
		if interval <= 0 {
			return fault.New("scan interval must be positive or replaced by a cron schedule")
		}

		return nil
	}

	if interval != 0 {
		return fault.New("scan interval and cron schedule are mutually exclusive")
	}

	_, err := reportclock.Parse(expression, zone)

	return err
}
