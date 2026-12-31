package config

import (
	"cmp"
	"net/url"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/pathutil"
)

const httpsScheme = "https"

// GitRemote returns the remote Git pushes to and fetches from. A path remote is resolved through trusted
// links only, like a source: Git follows its links as root, so one another user owns could steer every
// push and fetch anywhere, and its target would escape the check that keeps remotes out of sources.
func GitRemote(remote string) (string, error) { return resolveGitRemote(remote, trustedOwner) }

func resolveGitRemote(remote string, trusted func(uid uint32) bool) (string, error) {
	if !filepath.IsAbs(remote) {
		return remote, nil
	}

	resolved, err := resolveParent(filepath.Clean(remote)+"/.", trusted)

	return resolved, fault.Wrap("resolve Git remote", err)
}

func (c *Config) validatePublishing() error {
	settings := c.Storage.Git
	if !validBranch(settings.Branch) {
		return fault.New("storage.git.branch must be a valid Git branch name")
	}

	if settings.PushInterval <= 0 || settings.PushTimeout <= 0 {
		return fault.New("Git push_interval and push_timeout must be positive")
	}

	if settings.FetchInterval <= 0 || settings.FetchTimeout <= 0 {
		return fault.New("Git fetch_interval and fetch_timeout must be positive")
	}

	if settings.Bidirectional && settings.Remote == "" {
		return fault.New("bidirectional Git requires storage.git.remote")
	}

	return validateRemote(settings.Remote)
}

func validateRemote(remote string) error {
	if strings.ContainsRune(remote, 0) {
		return fault.New("Git remote must not contain a NUL byte")
	}

	if remote == "" || validObjectName(remote) || filepath.IsAbs(remote) {
		return nil
	}

	return validateRemoteURL(remote)
}

func validateRemoteURL(remote string) error {
	endpoint, err := url.Parse(remote)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "ssh" && endpoint.Scheme != httpsScheme) ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return fault.New("Git remote must be a remote name, absolute path, SSH URL or HTTPS URL")
	}

	if endpoint.User != nil {
		_, password := endpoint.User.Password()
		if password || endpoint.Scheme == httpsScheme {
			return fault.New("Git remote credentials must be configured outside the URL")
		}
	}

	if endpoint.Scheme == "ssh" && endpoint.Path == "" {
		return fault.New("SSH Git remote requires a repository path")
	}

	return validateEndpointPort(endpoint, "Git remote")
}

// A watched remote would be recorded again after every push. Check the paths first, then use
// the same resolved targets to detect conflicts between repositories.
func (c *Config) validateRemotes() error {
	reserved := c.InternalPaths()
	localTargets := make(map[string]string)

	for _, name := range c.Names() {
		locations := c.remoteLocations(name, trustedOwner)
		if len(locations) == 0 {
			continue
		}

		err := reservedRemote(name, locations, reserved)
		if err != nil {
			return err
		}

		err = overlappingRemote(name, locations[0], c)
		if err != nil {
			return err
		}

		localTargets[name] = locations[len(locations)-1]
	}

	return c.validateDistinctRemotes(localTargets)
}

// reservedRemote rejects a path remote that is, or whose trusted target is, inside state.
// Source patterns stay on the path as written: a trusted link that lands in a source is skipped when
// that source is resolved. State is not a source, so nothing later would notice the target.
func reservedRemote(name string, locations, reserved []string) error {
	for _, candidate := range locations {
		if pathutil.Within(reserved, candidate) {
			return fault.New("repository " + name + ": Git remote is inside reserved state: " + candidate)
		}
	}

	return nil
}

func overlappingRemote(name, remote string, cfg *Config) error {
	for _, other := range cfg.Names() {
		for _, source := range cfg.Repositories[other].Paths {
			if sourcesMayOverlap(remote, source) {
				return fault.New("repository " + name + ": Git remote overlaps source: " + remote + " and " + source)
			}
		}
	}

	return nil
}

// Unrelated histories cannot share a branch, and Git cannot store both a ref and a ref below it.
// A remote name may point anywhere and is not compared across repositories.
func (c *Config) validateDistinctRemotes(localTargets map[string]string) error {
	publishers := make(map[string][]string)

	for _, name := range c.Names() {
		settings := c.Repositories[name].Storage.Git
		if c.Repositories[name].Type != RepositoryGit || settings.Remote == "" || validObjectName(settings.Remote) {
			continue
		}

		remote := cmp.Or(localTargets[name], settings.Remote)

		for _, other := range publishers[remote] {
			branch := c.Repositories[other].Storage.Git.Branch
			if branch == settings.Branch {
				return fault.New("repositories " + other + " and " + name + " publish to the same Git branch: " +
					remote + " " + branch)
			}

			if Overlaps(branch, settings.Branch) {
				return fault.New("repositories " + other + " and " + name + " publish conflicting Git branches: " +
					branch + " and " + settings.Branch)
			}
		}

		publishers[remote] = append(publishers[remote], name)
	}

	return nil
}

// remoteLocations returns the clean configured path first and the publication target last.
// A missing or untrusted link stays as written: publication already fails those, and following an
// untrusted link here could be aimed at a reserved path to skip this check.
func (c *Config) remoteLocations(name string, trusted func(uid uint32) bool) []string {
	repo := c.Repositories[name]
	if repo.Type != RepositoryGit || !filepath.IsAbs(repo.Storage.Git.Remote) {
		return nil
	}

	remote := filepath.Clean(repo.Storage.Git.Remote)
	locations := []string{remote}

	resolved, err := resolveGitRemote(remote, trusted)
	if err == nil && resolved != remote {
		locations = append(locations, resolved)
	}

	return locations
}

func validBranch(branch string) bool {
	if branch == "" || branch == "@" || branch == "HEAD" || strings.HasPrefix(branch, "-") ||
		strings.HasSuffix(branch, ".") || strings.ContainsAny(branch, ` ~^:?*[\`) {
		return false
	}

	if strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.ContainsFunc(branch, unicode.IsControl) {
		return false
	}

	for part := range strings.SplitSeq(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}

	return true
}
