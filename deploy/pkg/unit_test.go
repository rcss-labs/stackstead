package deploy_test

import (
	"os"
	"strings"
	"testing"
)

// With the default KillMode, systemd signals the compose processes itself, and
// a stop during an image update could end a recreate half way.
func TestUnitLeavesStoppingComposeToTheServer(t *testing.T) {
	unit, err := os.ReadFile("../systemd/stackstead.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nKillMode=mixed\n") {
		t.Error("the unit must set KillMode=mixed")
	}
}
