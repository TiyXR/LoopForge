package gitwork

import (
	"errors"
	"testing"
)

func TestWindowsReviewRequiresSupportedMetadata(t *testing.T) {
	if _, err := readMetadataFile(nil, "HEAD", 80); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("unexpected metadata result: %v", err)
	}
	if _, _, err := reviewSnapshot(t.Context(), nil, checkoutMetadata{}, ""); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("unexpected snapshot result: %v", err)
	}
}
