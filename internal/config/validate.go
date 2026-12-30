package config

import (
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/inode64/fsledger/internal/pathutil"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filter"
)

const maxScanConcurrency = 256

const namePattern = `^[a-zA-Z0-9][a-zA-Z0-9._-]*$`

var (
	objectNamePattern = regexp.MustCompile(namePattern)
	auditKeyPattern   = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,31}$`)
)

func validObjectName(name string) bool { return objectNamePattern.MatchString(name) }

// Validate checks logical conflicts without reading disk. CheckPaths inspects log and state locations,
// and ResolveSources reads which sources currently exist.
func (c *Config) Validate() error {
	for _, check := range []func() error{
		c.validateGlobals, c.validateLogging, c.validateOptions, c.validateNotifiers, c.validateAI, c.validateReports,
	} {
		err := check()
		if err != nil {
			return err
		}
	}

	if len(c.Repositories) == 0 {
		return fault.New("at least one repository is required")
	}

	err := c.validateStores()
	if err != nil {
		return err
	}

	// A Git copy and a DB inventory may cover the same files: one keeps content, the other verifies it,
	// and each owns its state. Two repositories of one type would only duplicate work.
	seen := make(map[string][]string)

	for _, name := range c.Names() {
		kind := c.Repositories[name].Type

		err = c.validateRepository(name, seen[kind])
		if err != nil {
			return err
		}

		seen[kind] = append(seen[kind], c.Repositories[name].Paths...)
	}

	err = c.validateDedupe()
	if err != nil {
		return err
	}

	err = c.validateLocalRemotes()
	if err != nil {
		return err
	}

	return c.validateDistinctRemotes()
}

// validateDedupe keeps deduplication apart from monitoring. It changes the sources' extents, so it needs
// writable sources that a monitoring daemon must not have, and it only rescans and deduplicates: it
// neither watches events nor sends notifications or reports.
func (c *Config) validateDedupe() error {
	names := c.Names()
	dedupe := func(name string) bool { return c.Repositories[name].Type == RepositoryDedupe }

	if !slices.ContainsFunc(names, dedupe) {
		return nil
	}

	// Checked first: the other settings only matter once the repositories run in a daemon of their own.
	if slices.ContainsFunc(names, func(name string) bool { return !dedupe(name) }) {
		return fault.New("dedupe repositories cannot share a configuration with git or db repositories; " +
			"run them in a separate fsledgerd")
	}

	for _, name := range names {
		effective := c.ForRepository(name)

		switch {
		case effective.Watch.Backend != event.Polling:
			return fault.New("dedupe repository requires watch.backend polling: " + name)
		case len(effective.Notifications.Use)+len(effective.Notifications.Suspicious.Use) > 0:
			return fault.New("dedupe repository cannot use notifications: " + name)
		case effective.Reports.Enabled:
			return fault.New("dedupe repository cannot enable reports: " + name)
		}
	}

	return nil
}

// validateStores keeps repository state apart. Sources are kept out of it through InternalPaths,
// which holds every storage root these directories live under.
func (c *Config) validateStores() error {
	var stores []string

	for _, name := range c.Names() {
		root := c.RepositoryPath(name)
		for _, previous := range stores {
			if Overlaps(root, previous) {
				return fault.New("repository storage overlaps: " + root)
			}
		}

		stores = append(stores, root)
	}

	return nil
}

func (c *Config) validateRepository(name string, seen []string) error {
	if !validObjectName(name) {
		return fault.New("invalid repository name: " + name)
	}

	repo := c.Repositories[name]
	if repo.Storage.Git.Bidirectional && repo.Type != RepositoryGit {
		return fault.New("bidirectional synchronization requires a Git repository: " + name)
	}

	if repo.Type != RepositoryGit && repo.Type != RepositoryDB && repo.Type != RepositoryDedupe {
		return fault.New("invalid repository type: " + name)
	}

	effective := c.ForRepository(name)
	for _, check := range []func() error{effective.validateOptions, effective.validateLogging} {
		err := check()
		if err != nil {
			return fault.Wrap("repository "+name, err)
		}
	}

	if len(repo.Paths) == 0 {
		return fault.New("repository has no paths: " + name)
	}

	_, err := c.Matcher(name)
	if err != nil {
		return err
	}

	reserved := effective.InternalPaths()
	for index, path := range repo.Paths {
		err := effective.validateSource(path, seen, repo.Paths[:index], reserved)
		if err != nil {
			return err
		}
	}

	return nil
}

func (c *Config) validateOptions() error {
	for _, rules := range [][]filter.Rule{c.Commit.Defer, c.Notifications.Ignore, c.Notifications.Suspicious.Ignore} {
		_, err := filter.Compile(rules)
		if err != nil {
			return err
		}
	}

	for _, check := range []func() error{
		c.validateLocations, c.validateWatching, c.validateIntegrity, c.validateNotifications, c.validatePublishing,
		c.Reports.validate, c.Dedupe.validate,
	} {
		err := check()
		if err != nil {
			return err
		}
	}

	return nil
}

func (c *Config) validateGlobals() error {
	if !validObjectName(c.Server.Name) {
		return fault.New("invalid server name")
	}

	if c.Scan.MaxConcurrent < 1 || c.Scan.MaxConcurrent > maxScanConcurrency {
		return fault.New("scan.max_concurrent must be between 1 and 256")
	}

	if c.Scan.Workers < 1 || c.Scan.Workers > maxScanConcurrency {
		return fault.New("scan.workers must be between 1 and 256")
	}

	return CleanAbsolute(c.Runtime)
}

func (c *Config) validateLocations() error {
	err := CleanAbsolute(c.Storage.Path)
	if err != nil {
		return err
	}

	if Overlaps(c.Storage.Path, c.Runtime) {
		return fault.New("storage and runtime must be separate non-overlapping directories")
	}

	if c.Storage.Git.Timeout <= 0 {
		return fault.New("storage.git.timeout must be positive")
	}

	return nil
}

func (c *Config) validateWatching() error {
	if c.Attribution.Audit.Enabled &&
		!auditKeyPattern.MatchString(c.Attribution.Audit.Key) {
		return fault.New("Audit key must contain 1-31 letters, digits, dots, underscores or hyphens")
	}

	switch c.Watch.Backend {
	case BackendAuto, event.Fanotify, event.Inotify, event.Polling:
	default:
		return fault.New("invalid backend: " + c.Watch.Backend)
	}

	if c.Commit.Debounce <= 0 || c.Commit.MaxDelay < c.Commit.Debounce {
		return fault.New("durations must be positive and max_delay >= debounce")
	}

	if c.Watch.Backend != event.Polling && (!c.Watch.Reconcile.OnStart || !c.Watch.Reconcile.OnStop) {
		return fault.New("disabling watch.reconcile.on_start or on_stop requires polling")
	}

	return validateScanSchedule(c.Watch.Reconcile.Interval, c.Watch.Reconcile.Schedule, c.Watch.Reconcile.Timezone)
}

func (c *Config) validateIntegrity() error {
	if !slices.Contains(
		[]string{HashSHA256, HashSHA512, HashSHA512256, HashSHA3256, HashSHA3512, HashBLAKE3, HashXXHash64},
		c.Integrity.Hash.Algorithm,
	) {
		return fault.New("unsupported hash algorithm")
	}

	err := validateScanSchedule(c.Integrity.Hash.FullScanInterval,
		c.Integrity.Hash.FullScanSchedule, c.Integrity.Hash.FullScanTimezone)

	return fault.Wrap("hash full scan schedule", err)
}

func (c *Config) validateNotifications() error {
	_, err := filter.CompileKnownFiles(c.Notifications.IgnoreKnownFiles)
	if err != nil {
		return err
	}

	if c.Notifications.BatchWindow < 0 ||
		c.Notifications.MaxBatchWindow < c.Notifications.BatchWindow ||
		c.Notifications.MaxPending < 1 {
		return fault.New("invalid notification batching or queue limit")
	}

	// Without a batch window every change is delivered on its own at once: there is no window to extend.
	if c.Notifications.Debounce < 0 || c.Notifications.Debounce > c.Notifications.MaxBatchWindow ||
		(c.Notifications.Debounce > 0 && c.Notifications.BatchWindow == 0) {
		return fault.New("notification debounce must be between 0 and max_batch_window and requires batch_window")
	}

	for _, names := range [][]string{c.Notifications.Use, c.Notifications.Suspicious.Use} {
		err = c.validateDestinations(names)
		if err != nil {
			return err
		}
	}

	for _, name := range c.Notifications.Events {
		if !slices.Contains(notificationEvents(), name) {
			return fault.New("unknown notification event: " + name)
		}
	}

	return nil
}

func (c *Config) validateDestinations(names []string) error {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			return fault.New("duplicate notifier: " + name)
		}

		seen[name] = true
		if _, ok := c.Notifiers[name]; !ok {
			return fault.New("unknown notifier: " + name)
		}
	}

	return nil
}

func (c *Config) validateSource(path string, foreign, own, reserved []string) error {
	err := CleanAbsolute(path)
	if err != nil {
		return err
	}

	err = validateSourcePattern(path)
	if err != nil {
		return err
	}

	if path == "/" {
		return fault.New("cannot watch / directly; configure its subdirectories")
	}

	if pathutil.HasGitComponent(path) {
		return fault.New("cannot watch Git metadata: " + path)
	}

	err = outsideState(path, reserved)
	if err != nil {
		return err
	}

	if c.Logging.File != "" && Overlaps(path, c.Logging.File) {
		return fault.New("overlapping paths: " + path + " and " + c.Logging.File)
	}

	for _, other := range foreign {
		if sourcesMayOverlap(path, other) {
			return fault.New("overlapping paths: " + path + " and " + other)
		}
	}
	// Inside one repository a pattern may select below another entry; resolution keeps the outer root.
	for _, other := range own {
		if !SourcePattern(path) && !SourcePattern(other) && Overlaps(path, other) {
			return fault.New("overlapping paths: " + path + " and " + other)
		}
	}

	return nil
}

// validateSourcePattern bounds patterns to single components below a literal first directory.
func validateSourcePattern(path string) error {
	if !SourcePattern(path) {
		return nil
	}

	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if !doublestar.ValidatePattern(path) || strings.ContainsAny(path, "{}") ||
		slices.Contains(parts, "**") || SourcePattern(parts[0]) {
		return fault.New("unsupported source pattern: " + path)
	}

	return nil
}

// sourcesMayOverlap compares component by component; two patterns are assumed to match each other.
func sourcesMayOverlap(first, second string) bool {
	for {
		left, nextFirst, moreFirst := strings.Cut(first, "/")
		right, nextSecond, moreSecond := strings.Cut(second, "/")

		if left != right && !componentsMayMatch(left, right) {
			return false
		}

		if !moreFirst || !moreSecond {
			return true
		}

		first, second = nextFirst, nextSecond
	}
}

func componentsMayMatch(first, second string) bool {
	switch {
	case SourcePattern(first) && SourcePattern(second):
		return true
	case SourcePattern(first):
		matched, err := doublestar.Match(first, second)

		return err != nil || matched
	case SourcePattern(second):
		return componentsMayMatch(second, first)
	default:
		return first == second
	}
}

func outsideState(path string, reserved []string) error {
	if pathutil.Within(reserved, path) {
		return fault.New("source is inside reserved state: " + path)
	}

	return nil
}
