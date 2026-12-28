package config_test

import (
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/config"
)

func TestHostExpansionIgnoresComments(t *testing.T) {
	t.Setenv("HOST", "")

	var value map[string]string

	err := config.ParseFileDocument(strings.NewReader("# served by $HOST\nname: fixed # ${HOST}\n"), &value)
	if err != nil || len(value) != 1 || value["name"] != "fixed" {
		t.Fatal("comment requested HOST expansion", value, err)
	}

	err = config.ParseFileDocument(strings.NewReader("# served by $HOST\nname: '${HOST}'\n"), &value)
	if err == nil {
		t.Fatal("empty HOST accepted for a requested expansion")
	}
}

// Expanding HOST used to write the document again: a comment after a nested flow collection made it invalid, and an
// error named a line of the rewritten text instead of the line in the file.
func TestHostExpansionKeepsTheDocument(t *testing.T) {
	t.Setenv("HOST", "web01")

	cfg, err := config.Parse(strings.NewReader(`server: {name: "${HOST}"}
notifications:
  ignore:
    - {paths: [
        '/srv/www/*/cache/**', '/srv/www/*/tmp/**'
      ], # written by the site itself
      users: ['uid:33']}
`))
	if err != nil {
		t.Error("HOST expansion made a valid document invalid", err)
	} else if cfg.Server.Name != "web01" || len(cfg.Notifications.Ignore) != 1 {
		t.Error("HOST expansion changed the document", cfg.Server, cfg.Notifications.Ignore)
	}

	_, err = config.Parse(strings.NewReader("# header\n\n\nserver:\n  name: ${HOST}\n\n\nunexpected: true\n"))
	if err == nil || !strings.Contains(err.Error(), "line 8:") {
		t.Error("the error names another line than the file", err)
	}
}
