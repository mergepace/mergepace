package route

import (
	"context"
	"errors"
	"testing"
)

// A Source without the interface fails closed with a plain error.
func TestReadPatchesNoSource(t *testing.T) {
	t.Parallel()
	if _, err := ReadPatches(context.Background(), nil, "o", "r", 1); !errors.Is(err, ErrNoPatchSource) {
		t.Fatalf("err %v", err)
	}
}
