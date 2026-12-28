package domain

const (
	RepositoryProviderRunnerLocalGit  = "runner-local-git"
	RunnerCapabilityWindowsLocalGitV1 = "windows-local-git-v1"
)

// RunnerLocalGitBinding authorizes one repository on its owner's runner.
// The runner resolves the absolute source path from its protected local config.
type RunnerLocalGitBinding struct {
	Kind            string `json:"kind"`
	RunnerID        string `json:"runnerId"`
	OwnerUserID     int64  `json:"ownerUserId"`
	ProjectID       string `json:"projectId"`
	RepositoryID    string `json:"repositoryId"`
	BindingID       string `json:"bindingId"`
	BindingRevision int64  `json:"bindingRevision"`
	BaseRef         string `json:"baseRef"`
	Revoked         bool   `json:"revoked,omitempty"`
}

// RunnerLocalGitObservation carries no machine paths. It is reported on the
// Codex runtime in the runner's authenticated heartbeat.
type RunnerLocalGitObservation struct {
	BindingID       string `json:"bindingId"`
	BindingRevision int64  `json:"bindingRevision"`
	BaseRef         string `json:"baseRef"`
	ObservedCommit  string `json:"observedCommit,omitempty"`
	Ready           bool   `json:"ready"`
}

// RunnerLocalGitSnapshot freezes the exact binding and expected source commit.
type RunnerLocalGitSnapshot struct {
	RunnerLocalGitBinding
	BaseCommit string `json:"baseCommit"`
}
