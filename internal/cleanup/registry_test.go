package cleanup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChimdumebiNebolisa/Backline/internal/model"
)

func TestRegistryRemovesOnlyOwnedChild(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "run", "shared")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	registry := NewRegistry("bl-test")
	if err := registry.RegisterPath(root, target); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterPath(root, root); err == nil {
		t.Fatal("expected owned root rejection")
	}
	if err := registry.RegisterPath(root, outside); err == nil {
		t.Fatal("expected outside path rejection")
	}
	result := registry.Cleanup(context.Background(), false)
	if result.Status != model.StagePass {
		t.Fatalf("cleanup = %#v", result)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target still exists: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside path changed: %v", err)
	}
}

func TestRegistryRetentionPrintsResources(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "run")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry("bl-test")
	if err := registry.RegisterPath(root, target); err != nil {
		t.Fatal(err)
	}
	result := registry.Cleanup(context.Background(), true)
	if result.Status != model.StageSkipped || len(result.Remaining) != 1 {
		t.Fatalf("retention = %#v", result)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("retained path missing: %v", err)
	}
}

func TestCleanupVerifiesResourcesAfterFallbackRemoval(t *testing.T) {
	for _, removeErr := range []error{nil, errors.New("individual remove failed")} {
		name := "resource remained after individual removal"
		if removeErr != nil {
			name = "individual removal returned an error"
		}
		t.Run(name, func(t *testing.T) {
			present := true
			exists := func(context.Context) (bool, error) { return present, nil }
			registry := NewRegistry("bl-test")
			if err := registry.Register(Resource{
				Kind: "sweep", ID: "bl-test", Exists: exists,
				Remove: func(context.Context) error {
					present = false
					return nil
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := registry.Register(Resource{
				Kind: "container", ID: "run-container", Exists: exists,
				Remove: func(context.Context) error { return removeErr },
			}); err != nil {
				t.Fatal(err)
			}

			result := registry.Cleanup(t.Context(), false)
			if result.Status != model.StagePass || len(result.Remaining) != 0 || present {
				t.Fatalf("expected verified cleanup after the sweep, got %+v (present=%t)", result, present)
			}
		})
	}
}

func TestCleanupReportsResourcesThatRemainOrCouldNotBeVerified(t *testing.T) {
	for _, test := range []struct {
		name      string
		exists    bool
		verifyErr error
		want      string
	}{
		{name: "still present", exists: true, want: "container:run-container remains"},
		{name: "verification failed", verifyErr: errors.New("inspection unavailable"), want: "inspection unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry := NewRegistry("bl-test")
			if err := registry.Register(Resource{
				Kind: "container", ID: "run-container", ManualCommand: "manual cleanup",
				Remove: func(context.Context) error { return errors.New("remove unavailable") },
				Exists: func(context.Context) (bool, error) { return test.exists, test.verifyErr },
			}); err != nil {
				t.Fatal(err)
			}
			result := registry.Cleanup(t.Context(), false)
			if result.Status != model.StageError || len(result.Remaining) != 1 {
				t.Fatalf("expected reported cleanup failure, got %+v", result)
			}
			for _, want := range []string{test.want, "remove unavailable", "manual cleanup"} {
				if !strings.Contains(result.Remaining[0], want) {
					t.Fatalf("remaining = %q, want it to include %q", result.Remaining[0], want)
				}
			}
		})
	}
}
