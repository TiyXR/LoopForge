//go:build !windows

package runner

import (
	"errors"

	"agentflow/internal/domain"
)

func ProjectDesktopTask(domain.RunnerTask) (domain.RunnerTask, error) {
	return domain.RunnerTask{}, errors.New("desktop scripts require Windows")
}
