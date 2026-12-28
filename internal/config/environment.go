package config

import (
	"os"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v4"

	"github.com/inode64/fsledger/internal/fault"
)

var hostVariable = regexp.MustCompile(`\$\{HOST\}|\$HOST\b`)

// expandHost replaces HOST in the parsed document: the contents of the environment cannot introduce YAML fields, and
// later errors still name the lines of the file. It returns how many bytes the replacements added.
func expandHost(document *yaml.Node) (int, error) {
	// Comments may mention HOST without requesting it; only scalars count.
	if !referencesHost(document) {
		return 0, nil
	}

	host, present := os.LookupEnv("HOST")
	if !present {
		name, err := os.Hostname()
		if err != nil {
			return 0, fault.Wrap("resolve HOST", err)
		}

		host = name
	}

	if host == "" {
		return 0, fault.New("HOST must not be empty")
	}

	return expandHostNode(document, host), nil
}

func referencesHost(node *yaml.Node) bool {
	if hostScalar(node) && hostVariable.MatchString(node.Value) {
		return true
	}

	return slices.ContainsFunc(node.Content, referencesHost)
}

func expandHostNode(node *yaml.Node, host string) int {
	added := 0

	if hostScalar(node) {
		expanded := hostVariable.ReplaceAllLiteralString(node.Value, host)
		added = len(expanded) - len(node.Value)
		node.Value = expanded
	}

	for _, child := range node.Content {
		added += expandHostNode(child, host)
	}

	return added
}

// String scalars, keys included, are the only nodes HOST expansion rewrites.
func hostScalar(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!str"
}
