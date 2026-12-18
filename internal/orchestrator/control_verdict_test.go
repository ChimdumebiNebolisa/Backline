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

func TestScenarioComponentCheckAttribution(t *testing.T) {
	command, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		stage          string
		classification string
		exitedRole     string
		interrupt      bool
		want           model.VerdictStatus
	}{
		{
			name: "candidate exits during second base control", stage: "base_with_candidate_control",
			classification: "mixed", exitedRole: "candidate", want: model.VerdictInconclusive,
		},
		{
			name: "base exits during second base control", stage: "base_with_candidate_control",
			classification: "mixed", exitedRole: "base", want: model.VerdictFail,
		},
		{
			name: "candidate exits during coexistence", stage: "coexistence",
			classification: "mixed", exitedRole: "candidate", want: model.VerdictFail,
		},
		{
			name: "interrupted coexistence readiness check", stage: "coexistence",
			classification: "mixed", interrupt: true, want: model.VerdictInconclusive,
		},
		{
			name: "interrupted rollback readiness check", stage: "rollback",
			classification: "rollback", interrupt: true, want: model.VerdictInconclusive,
		},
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
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runner := scenarioInspectRunner{exited: tc.exitedRole}
			service := config.Component{Name: "api", Run: config.ComponentRun{Readiness: config.Readiness{Type: "docker-health"}}}
			base := components.Instance{Role: "base", Container: "base", Component: service}
			if tc.interrupt {
				runner.cancel = cancel
				base.Component.Run.Readiness = config.Readiness{Type: "http", Path: "/ready"}
				base.Endpoint = &components.Endpoint{Host: "127.0.0.1", Port: 1, Scheme: "http"}
			}
			docker := dockerops.New(runner)
			e := execution{
				owner:        &Orchestrator{docker: docker, components: components.New(docker)},
				preparation:  &preflight.Preparation{BaseWorktree: root, CandidateWorktree: root},
				session:      session,
				workloads:    workloads.New(processrun.NewRunner(), session),
				scenarioRoot: filepath.Join(root, "scenarios"),
				shared:       compose.Environment{ContainerIDs: map[string]string{"db": "shared"}},
				base:         []components.Instance{base},
				candidate:    []components.Instance{{Role: "candidate", Container: "candidate", Component: service}},
			}
			scenario := config.Scenario{
				Name:   "passing workload",
				Repeat: 1,
				Steps: []config.Step{{
					Name: "pass", Command: []string{command, "-test.run=^$"}, CWDRevision: "base", TimeoutSeconds: 20,
				}},
			}

			stage := e.runScenarioStage(ctx, tc.stage, []config.Scenario{scenario}, tc.classification)
			if len(e.steps) != 1 || e.steps[0].Outcome != model.StagePass {
				t.Fatalf("expected passing workload, got %+v", e.steps)
			}
			result := verdicts.Classify(e.evidence)
			got := result.Mixed
			if tc.classification == "rollback" {
				got = result.Rollback
			}
			if got.Status != tc.want {
				t.Fatalf("%s verdict = %+v, want %s", tc.classification, got, tc.want)
			}
			wantProjectFailure := !tc.interrupt
			if stage.Passed || stage.OperationalFailure || stage.ProjectFailure != wantProjectFailure || stage.Incomplete != tc.interrupt {
				t.Fatalf("unexpected stage result: %+v", stage)
			}
			if tc.interrupt {
				if len(e.stages) != 1 || e.stages[0].Outcome != model.StageIncomplete || len(e.stages[0].ReasonCodes) != 1 || e.stages[0].ReasonCodes[0] != model.ReasonInterrupted {
					t.Fatalf("expected an interrupted stage, got %+v", e.stages)
				}
			} else if len(got.ReasonCodes) != 1 || got.ReasonCodes[0] != model.ReasonRequiredComponentExited {
				t.Fatalf("verdict = %+v, want REQUIRED_COMPONENT_EXITED", got)
			}
		})
	}
}

type scenarioInspectRunner struct {
	exited string
	cancel context.CancelFunc
}

func (r scenarioInspectRunner) Run(_ context.Context, command processrun.Command) processrun.Result {
	return processrun.Result{Err: fmt.Errorf("unexpected command %s %v", command.Name, command.Args)}
}

func (r scenarioInspectRunner) Output(_ context.Context, _, name string, args ...string) ([]byte, error) {
	if name != "docker" || len(args) != 2 || args[0] != "inspect" {
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
	if args[1] == "base" && r.cancel != nil {
		r.cancel()
	}
	if args[1] == r.exited {
		return []byte(`[{"State":{"Running":false,"ExitCode":1}}]`), nil
	}
	return []byte(`[{"State":{"Running":true,"Health":{"Status":"healthy"}}}]`), nil
}
