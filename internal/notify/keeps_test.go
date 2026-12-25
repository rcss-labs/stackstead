package notify

import (
	"net/url"
	"testing"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/secret"
)

// A stored URL that cannot be read must not let stored secrets follow a new one.
func TestKeepsToServerRefusesWhenTheStoredURLIsUnreadable(t *testing.T) {
	u, err := url.Parse("https://new.example/hook")
	if err != nil {
		t.Fatal(err)
	}
	var old Channel
	old.Secrets.URL = secret.Secret("http://[broken")
	old.Secrets.SigningSecret = secret.Secret("fake-signing-secret-1234")
	if err := keepsToServer(u, old, apitypes.NotificationChannelRequest{}); err == nil {
		t.Fatal("stored signing secret kept for another server")
	}
}
