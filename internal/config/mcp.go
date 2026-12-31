package config

import (
	"maps"
	"path/filepath"
	"slices"

	"github.com/inode64/fsledger/internal/fault"
)

// MCPFile names the MCP clients. It lives next to the main configuration file.
const MCPFile = "mcp.yaml"

// Access is what an MCP client may ask for. The names are shared with other tools that serve MCP.
type Access string

// Access levels, each including the ones before it. No tool of fsledger changes the system, so write and admin
// give what backup does.
const (
	AccessRead   Access = "read"
	AccessBackup Access = "backup"
	AccessWrite  Access = "write"
	AccessAdmin  Access = "admin"
)

func accessLevels() []Access { return []Access{AccessRead, AccessBackup, AccessWrite, AccessAdmin} }

// Reaches reports whether a client with this access may use a tool of the given level.
func (access Access) Reaches(level Access) bool {
	levels := accessLevels()
	required := slices.Index(levels, level)

	return required >= 0 && slices.Index(levels, access) >= required
}

// MCPAccess reads the access of an MCP client from the file next to the main configuration at path. A client the
// file does not name has none, so that removing it there revokes it.
func MCPAccess(path, client string) (Access, error) {
	canonical, err := configurationPath(path)
	if err != nil {
		return "", err
	}

	var settings struct {
		Clients map[string]struct {
			Access Access `yaml:"access"`
		} `yaml:"clients"`
	}

	loader := catalogLoader{seen: make(map[string]bool), bytes: 0}

	err = loader.read(filepath.Join(filepath.Dir(canonical), MCPFile), &settings)
	if err != nil {
		return "", fault.Wrap("read MCP clients", err)
	}

	for _, name := range slices.Sorted(maps.Keys(settings.Clients)) {
		if !slices.Contains(accessLevels(), settings.Clients[name].Access) {
			return "", fault.New(MCPFile + ": the access of client " + name + " must be read, backup, write or admin")
		}
	}

	entry, named := settings.Clients[client]
	if !named {
		return "", fault.New(MCPFile + " names no client " + client)
	}

	return entry.Access, nil
}
