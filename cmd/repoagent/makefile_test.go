package main

import (
	"os/exec"
	"testing"
)

// The shared deploy skips the smoke test and rollback unless this dry run passes,
// and make runs any recipe line that mentions $(MAKE) even under -n.
func TestSmokeTargetPassesTheDeploysDryRun(t *testing.T) {
	cmd := exec.Command("make", "-n", "smoke", "IMAGE_TAG=probe")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make -n smoke: %v\n%s", err, out)
	}
}
