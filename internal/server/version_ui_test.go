package server

import (
	"os/exec"
	"testing"
)

func TestVersionManagementUI(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for dashboard behavior tests")
	}
	if output, err := exec.Command(node, "--test", "testdata/version_ui_test.cjs").CombinedOutput(); err != nil {
		t.Fatalf("version management UI tests: %v\n%s", err, output)
	}
}
