package gitwork

import (
	"context"
	"errors"
	"fmt"
	"os"
)

func reviewSnapshot(context.Context, *os.Root, checkoutMetadata, string) (string, string, error) {
	return "", "", fmt.Errorf("Git review snapshots on Windows: %w", errors.ErrUnsupported)
}

func openMetadataFile(*os.Root, string) (*os.File, error) {
	return nil, fmt.Errorf("Git worktree metadata on Windows: %w", errors.ErrUnsupported)
}
