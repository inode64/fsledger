package config

import (
	"strings"
	"testing"
)

func TestDuplicateNotifierNamesAreRejected(t *testing.T) {
	t.Parallel()

	cfg, err := Parse(strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}

	cfg.Notifiers = make(map[string]Notifier)
	cfg.Notifiers["sink"] = Notifier{}
	cfg.Notifications.Use = []string{"sink", "sink"}

	err = cfg.validateNotifications()
	if err == nil || !strings.Contains(err.Error(), "duplicate notifier") {
		t.Fatal("duplicated destination accepted", err)
	}
}

func TestMailPortBounds(t *testing.T) {
	t.Parallel()

	for _, port := range []string{"0", "65536", "999999999999999999999999"} {
		_, err := MailURL("smtps://mail.example:" + port)
		if err == nil {
			t.Fatal("accepted invalid port", port)
		}
	}

	for _, port := range []string{"1", "465", "65535"} {
		_, err := MailURL("smtps://mail.example:" + port)
		if err != nil {
			t.Fatal("rejected valid port", port, err)
		}
	}
}

func TestEndpointPortBounds(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		port  string
		valid bool
	}{
		{"", true},
		{":1", true},
		{":65535", true},
		{":0", false},
		{":65536", false},
		{":999999999999999999999999", false},
	} {
		hook := Notifier{
			Type: NotifierSlack, URL: "https://hooks.example" + test.port + "/private-hook",
			DSN: "", From: "", Template: "", To: nil,
		}
		for name, err := range map[string]error{
			"Slack":     validateTransport(hook),
			"AI":        validateAIEndpoint("https://ai.example" + test.port + "/v1"),
			"local AI":  validateAIEndpoint("http://[::1]" + test.port + "/v1"),
			"Git SSH":   validateRemote("ssh://git@git.example" + test.port + "/project"),
			"Git HTTPS": validateRemote("https://git.example" + test.port + "/project"),
		} {
			if (err == nil) != test.valid {
				t.Errorf("%s port %q: valid = %t, error = %v", name, test.port, test.valid, err)
			}

			if err != nil && strings.Contains(err.Error(), "private-hook") {
				t.Errorf("%s exposed the webhook path", name)
			}
		}
	}
}
