package config

import (
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/reportclock"
)

// Report formats: every observation in bounded parts, or totals of the period with a sample of paths.
const (
	ReportDetailed = "detailed"
	ReportSummary  = "summary"
)

// Reports independently selects scheduled email delivery for one repository.
type Reports struct {
	Format    string   `yaml:"format"`
	Schedule  string   `yaml:"schedule"`
	Timezone  string   `yaml:"timezone"`
	Use       []string `yaml:"use"`
	AI        ReportAI `yaml:"ai"`
	Enabled   bool     `yaml:"enabled"`
	SendEmpty bool     `yaml:"send_empty"`
}

// ReportAI grants explicit metadata-only access to selected paths.
type ReportAI struct {
	Input    string   `yaml:"input"`
	Profiles []string `yaml:"profiles"`
	Include  []string `yaml:"include"`
	Enabled  bool     `yaml:"enabled"`
}

func (settings Reports) validate() error {
	if settings.Format != ReportDetailed && settings.Format != ReportSummary {
		return fault.New("reports.format must be detailed or summary")
	}

	_, err := reportclock.Parse(settings.Schedule, settings.Timezone)
	if err != nil {
		return err
	}

	if settings.Enabled && len(settings.Use) == 0 {
		return fault.New("enabled reports require email destinations in reports.use")
	}

	if settings.AI.Input != "metadata" {
		return fault.New("reports.ai.input currently supports only metadata")
	}

	if settings.AI.Enabled && (len(settings.AI.Profiles) == 0 || len(settings.AI.Include) == 0) {
		return fault.New("report AI requires profiles and an explicit include allowlist")
	}

	return fault.Wrap("reports.ai.include", ValidateAIIncludes(settings.AI.Include))
}

func (c *Config) validateReports() error {
	err := c.validateReportSelection(c.Reports)
	if err != nil {
		return fault.Wrap("global reports", err)
	}

	for _, name := range c.Names() {
		err = c.validateReportSelection(c.Repositories[name].Reports)
		if err != nil {
			return fault.Wrap("repository "+name, err)
		}
	}

	return nil
}

func (c *Config) validateReportSelection(settings Reports) error {
	seen := make(map[string]bool)
	for _, name := range settings.Use {
		if seen[name] {
			return fault.New("duplicate report notifier: " + name)
		}

		seen[name] = true

		notifier, exists := c.Notifiers[name]
		if !exists || notifier.Type != NotifierEmail {
			return fault.New("reports require an existing email notifier: " + name)
		}
	}

	clear(seen)

	for _, name := range settings.AI.Profiles {
		if seen[name] {
			return fault.New("duplicate report AI profile: " + name)
		}

		seen[name] = true
		if _, exists := c.AI[name]; !exists {
			return fault.New("unknown report AI profile: " + name)
		}
	}

	_, err := CompileAIRedaction(c.AI, settings.AI.Profiles)

	return fault.Wrap("report AI redaction", err)
}
