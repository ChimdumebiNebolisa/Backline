package orchestrator

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/ChimdumebiNebolisa/Backline/internal/artifacts"
	"github.com/ChimdumebiNebolisa/Backline/internal/cleanup"
	"github.com/ChimdumebiNebolisa/Backline/internal/components"
	"github.com/ChimdumebiNebolisa/Backline/internal/compose"
	"github.com/ChimdumebiNebolisa/Backline/internal/config"
	"github.com/ChimdumebiNebolisa/Backline/internal/dockerops"
	"github.com/ChimdumebiNebolisa/Backline/internal/hooks"
	"github.com/ChimdumebiNebolisa/Backline/internal/model"
	"github.com/ChimdumebiNebolisa/Backline/internal/preflight"
	processrun "github.com/ChimdumebiNebolisa/Backline/internal/process"
	"github.com/ChimdumebiNebolisa/Backline/internal/verdicts"
)

func TestRollbackFreshBaseReadinessVerdict(t *testing.T) {
	for _, test := range []struct {
		name              string
		cancel            bool
		inspection        string
		inspectErr        error
		sharedUnhealthy   bool
		outageAtEntry     bool
		sharedInspectErr  error
		cutoverIncomplete bool
		trafficIncomplete bool
		mutationMissing   bool
		priorReason       model.ReasonCode
		status            model.VerdictStatus
		reason            model.ReasonCode
	}{
		{
			name: "interrupted while waiting for health", cancel: true,
			inspection: `[{"State":{"Running":true,"Health":{"Status":"starting"}}}]`,
			status:     model.VerdictInconclusive, reason: model.ReasonInterrupted,
		},
		{
			name: "fresh base exited", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			status: model.VerdictFail, reason: model.ReasonBaseRestartFailed,
		},
		{
			name: "shared service already stopped when rollback begins", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			sharedUnhealthy: true, outageAtEntry: true,
			status: model.VerdictInconclusive, reason: model.ReasonSharedEnvironmentFailed,
		},
		{
			name: "fresh base exited after shared service stopped", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			sharedUnhealthy: true,
			status:          model.VerdictInconclusive, reason: model.ReasonSharedEnvironmentFailed,
		},
		{
			name: "fresh base exited when shared service could not be inspected", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			sharedInspectErr: errors.New("shared service inspection unavailable"),
			status:           model.VerdictInconclusive, reason: model.ReasonSharedEnvironmentFailed,
		},
		{
			name: "fresh base exited after failed cutover", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			cutoverIncomplete: true, trafficIncomplete: true, mutationMissing: true,
			priorReason: model.ReasonCandidateOnlyHookFailed,
			status:      model.VerdictInconclusive, reason: model.ReasonBaseRestartFailed,
		},
		{
			name: "fresh base exited after partial candidate traffic", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			trafficIncomplete: true, priorReason: model.ReasonCandidateTrafficIncomplete,
			status: model.VerdictInconclusive, reason: model.ReasonBaseRestartFailed,
		},
		{
			name: "fresh base exited without a mutating scenario", inspection: `[{"State":{"Running":false,"ExitCode":1}}]`,
			mutationMissing: true, priorReason: model.ReasonNoCandidateMutationScenarioRan,
			status: model.VerdictInconclusive, reason: model.ReasonBaseRestartFailed,
		},
		{
			name: "Docker inspection failed", inspectErr: errors.New("Docker unavailable"),
			status: model.VerdictInconclusive, reason: model.ReasonOrchestrationError,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runner := &rollbackReadinessRunner{}
			runner.inspect = func(container string) ([]byte, error) {
				if container == "shared-db" {
					if test.outageAtEntry || runner.createdBase {
						if test.sharedInspectErr != nil {
							return nil, test.sharedInspectErr
						}
						if test.sharedUnhealthy {
							return []byte(`[{"State":{"Running":false}}]`), nil
						}
					}
					return []byte(`[{"State":{"Running":true,"Health":{"Status":"healthy"}}}]`), nil
				}
				if test.cancel {
					cancel()
				}
				return []byte(test.inspection), test.inspectErr
			}
			docker := dockerops.New(runner)
			root := t.TempDir()
			session, err := artifacts.NewSession(root, "bl-test", 4096, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			e := execution{
				owner: &Orchestrator{docker: docker, components: components.New(docker)},
				preparation: &preflight.Preparation{Config: config.Config{
					Release: config.Release{Components: []config.Component{{
						Name: "api",
						Run:  config.ComponentRun{Readiness: config.Readiness{Type: "docker-health", TimeoutSeconds: 30}},
					}}},
				}},
				session:   session,
				registry:  cleanup.NewRegistry(session.RunID),
				imageRefs: map[string]map[string]string{"base": {"api": "base-image"}},
				machine:   &StateMachine{current: StateRollback},
				shared:    compose.Environment{ContainerIDs: map[string]string{"db": "shared-db"}},
			}
			if test.outageAtEntry {
				command, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				e.hooks = hooks.New(processrun.NewRunner(), docker)
				e.preparation.BaseWorktree = root
				e.preparation.Config.Lifecycle.Rollback = []config.Hook{{
					Name: "prepare", Revision: "base", Runner: config.HookRunner{Type: "host"},
					Command: []string{command, "-test.run=^$"}, TimeoutSeconds: 20,
				}}
			}
			e.evidence.CandidateOnlyCompleted = !test.cutoverIncomplete
			e.evidence.CandidateTrafficCompleted = !test.trafficIncomplete
			e.evidence.CandidateMutationRan = !test.mutationMissing
			var wantReasons []model.ReasonCode
			if test.priorReason != "" {
				e.evidence.RollbackUncertaintyReasons = []model.ReasonCode{test.priorReason}
				wantReasons = append(wantReasons, test.priorReason)
			}
			wantReasons = append(wantReasons, test.reason)

			e.runRollback(ctx)
			if test.outageAtEntry && (runner.createdBase || e.evidence.RollbackHooksCompleted) {
				t.Fatalf("rollback started dependent work during the outage (hook=%t base=%t)", e.evidence.RollbackHooksCompleted, runner.createdBase)
			}
			result := verdicts.Classify(e.evidence)
			got := result.Rollback
			if got.Status != test.status || !slices.Equal(got.ReasonCodes, wantReasons) {
				t.Fatalf("rollback = %s %v, want %s %v", got.Status, got.ReasonCodes, test.status, wantReasons)
			}
			if test.reason == model.ReasonSharedEnvironmentFailed && (result.ExitCode != model.ExitOrchestrationError || len(e.operational) != 1) {
				t.Fatalf("expected shared-service operational error, got exit %d and errors %v", result.ExitCode, e.operational)
			}
		})
	}
}

type rollbackReadinessRunner struct {
	inspect     func(container string) ([]byte, error)
	createdBase bool
}

func (r *rollbackReadinessRunner) Run(_ context.Context, cmd processrun.Command) processrun.Result {
	result := processrun.Result{Launched: true}
	if cmd.Args[0] == "create" {
		r.createdBase = true
		result.Stdout = []byte("fresh-base")
	}
	return result
}

func (r *rollbackReadinessRunner) Output(_ context.Context, _, _ string, args ...string) ([]byte, error) {
	return r.inspect(args[1])
}
