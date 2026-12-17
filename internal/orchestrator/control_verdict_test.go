package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ChimdumebiNebolisa/Backline/internal/artifacts"
	"github.com/ChimdumebiNebolisa/Backline/internal/components"
	"github.com/ChimdumebiNebolisa/Backline/internal/compose"
	"github.com/ChimdumebiNebolisa/Backline/internal/config"
	"github.com/ChimdumebiNebolisa/Backline/internal/dockerops"
	"github.com/ChimdumebiNebolisa/Backline/internal/model"
	"github.com/ChimdumebiNebolisa/Backline/internal/preflight"
	processrun "github.com/ChimdumebiNebolisa/Backline/internal/process"
	"github.com/ChimdumebiNebolisa/Backline/internal/verdicts"
	"github.com/ChimdumebiNebolisa/Backline/internal/workloads"
)

func TestMixedVerdictWhenComponentExitsAfterScenario(t *testing.T) {
	command, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		stage      string
		exitedRole string
		want       model.VerdictStatus
	}{
		{"candidate exits during second base control", "base_with_candidate_control", "candidate", model.VerdictInconclusive},
		{"base exits during second base control", "base_with_candidate_control", "base", model.VerdictFail},
		{"candidate exits during coexistence", "coexistence", "candidate", model.VerdictFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			session, err := artifacts.NewSession(root, "bl-control-verdict", 8192, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := session.Close(); err != nil {
					t.Error(err)
				}
			})
			docker := dockerops.New(inspectExitedComponent{container: tc.exitedRole})
			service := config.Component{Name: "api", Run: config.ComponentRun{Readiness: config.Readiness{Type: "docker-health"}}}
			e := execution{
				owner:        &Orchestrator{docker: docker, components: components.New(docker)},
				preparation:  &preflight.Preparation{BaseWorktree: root, CandidateWorktree: root},
				session:      session,
				workloads:    workloads.New(processrun.NewRunner(), session),
				scenarioRoot: filepath.Join(root, "scenarios"),
				shared:       compose.Environment{ContainerIDs: map[string]string{"db": "shared"}},
				base:         []components.Instance{{Role: "base", Container: "base", Component: service}},
				candidate:    []components.Instance{{Role: "candidate", Container: "candidate", Component: service}},
			}
			scenario := config.Scenario{
				Name:   "passing workload",
				Repeat: 1,
				Steps: []config.Step{{
					Name: "pass", Command: []string{command, "-test.run=^$"}, CWDRevision: "base", TimeoutSeconds: 20,
				}},
			}

			stage := e.runScenarioStage(context.Background(), tc.stage, []config.Scenario{scenario}, "mixed")
			if len(e.steps) != 1 || e.steps[0].Outcome != model.StagePass {
				t.Fatalf("expected passing workload, got %+v", e.steps)
			}
			if stage.Passed || !stage.ProjectFailure || stage.OperationalFailure {
				t.Fatalf("expected a component failure during the stage, got %+v", stage)
			}
			got := verdicts.Classify(e.evidence).Mixed
			if got.Status != tc.want || len(got.ReasonCodes) != 1 || got.ReasonCodes[0] != model.ReasonRequiredComponentExited {
				t.Fatalf("mixed verdict = %+v, want %s with REQUIRED_COMPONENT_EXITED", got, tc.want)
			}
		})
	}
}

type inspectExitedComponent struct {
	container string
}

func (r inspectExitedComponent) Run(_ context.Context, command processrun.Command) processrun.Result {
	return processrun.Result{Err: fmt.Errorf("unexpected command %s %v", command.Name, command.Args)}
}

func (r inspectExitedComponent) Output(_ context.Context, _, name string, args ...string) ([]byte, error) {
	if name != "docker" || len(args) != 2 || args[0] != "inspect" {
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
	if args[1] == r.container {
		return []byte(`[{"State":{"Running":false,"ExitCode":1}}]`), nil
	}
	return []byte(`[{"State":{"Running":true,"Health":{"Status":"healthy"}}}]`), nil
}
