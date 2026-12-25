package runtime

import (
	"context"
	"strings"
	"testing"
)

func TestWorkspaceEnvironmentIdentityStableAcrossHandlesAndChangesWithEnvironment(t *testing.T) {
	workspace := t.TempDir()
	a := &localSandbox{workspace: workspace, environment: map[string]string{"FLAG": "one"}}
	first, err := SandboxEnvironmentIdentity(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	second, err := SandboxEnvironmentIdentity(context.Background(), &localSandbox{workspace: workspace, environment: map[string]string{"FLAG": "one"}})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("same environment handle changed epoch")
	}
	third, err := SandboxEnvironmentIdentity(context.Background(), &localSandbox{workspace: workspace, environment: map[string]string{"FLAG": "two"}})
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatal("different environment reused preparation epoch")
	}
	if strings.Contains(third, "two") {
		t.Fatal("raw environment leaked into identity")
	}
}
