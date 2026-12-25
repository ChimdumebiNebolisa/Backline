package orchestrator

import (
	"context"
	"slices"
	"testing"

	"github.com/ChimdumebiNebolisa/Backline/internal/artifacts"
	"github.com/ChimdumebiNebolisa/Backline/internal/cleanup"
	"github.com/ChimdumebiNebolisa/Backline/internal/dockerops"
	"github.com/ChimdumebiNebolisa/Backline/internal/model"
	processrun "github.com/ChimdumebiNebolisa/Backline/internal/process"
)

func TestRunLabelCleanupRemovesContainersBeforeImages(t *testing.T) {
	const runID = "bl-cleanup-order"
	runner := &cleanupDependencyRunner{
		t: t, label: "label=" + dockerops.LabelRunID + "=" + runID,
		containerExists: true, imageExists: true,
	}
	e := execution{
		owner:    &Orchestrator{docker: dockerops.New(runner)},
		session:  &artifacts.Session{RunID: runID},
		registry: cleanup.NewRegistry(runID),
	}

	// Simulate a run-owned container found only by the fallback label sweep.
	e.registerRunLabeledResources()
	result := e.registry.Cleanup(t.Context(), false)

	if result.Status != model.StagePass || runner.containerExists || runner.imageExists {
		t.Fatalf("expected the sweep to remove the container and its image, got %+v (container=%t image=%t)", result, runner.containerExists, runner.imageExists)
	}
}

type cleanupDependencyRunner struct {
	t               *testing.T
	label           string
	containerExists bool
	imageExists     bool
}

func (r *cleanupDependencyRunner) Run(_ context.Context, command processrun.Command) processrun.Result {
	r.t.Helper()
	if command.Name != "docker" {
		r.t.Fatalf("unexpected command %q", command.Name)
	}
	switch {
	case slices.Equal(command.Args, []string{"rm", "--force", "--volumes", "run-container"}):
		r.containerExists = false
	case slices.Equal(command.Args, []string{"image", "rm", "--force", "run-image"}):
		if r.containerExists {
			return processrun.Result{Launched: true, ExitCode: 1, Stderr: []byte("image is used by a running container")}
		}
		r.imageExists = false
	default:
		r.t.Fatalf("unexpected Docker command %v", command.Args)
	}
	return processrun.Result{Launched: true}
}

func (r *cleanupDependencyRunner) Output(_ context.Context, _, name string, args ...string) ([]byte, error) {
	r.t.Helper()
	if name != "docker" {
		r.t.Fatalf("unexpected command %q", name)
	}
	switch {
	case slices.Equal(args, []string{"container", "ls", "--all", "--quiet", "--filter", r.label}):
		if r.containerExists {
			return []byte("run-container\n"), nil
		}
	case slices.Equal(args, []string{"image", "ls", "--quiet", "--filter", r.label}):
		if r.imageExists {
			return []byte("run-image\n"), nil
		}
	default:
		r.t.Fatalf("unexpected Docker command %v", args)
	}
	return nil, nil
}
