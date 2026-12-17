package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ChimdumebiNebolisa/Backline/internal/artifacts"
	"github.com/ChimdumebiNebolisa/Backline/internal/cleanup"
	"github.com/ChimdumebiNebolisa/Backline/internal/components"
	"github.com/ChimdumebiNebolisa/Backline/internal/config"
	"github.com/ChimdumebiNebolisa/Backline/internal/dockerops"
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
			docker := dockerops.New(&rollbackReadinessRunner{
				inspect: func() ([]byte, error) {
					if test.cancel {
						cancel()
					}
					return []byte(test.inspection), test.inspectErr
				},
			})
			session, err := artifacts.NewSession(t.TempDir(), "bl-test", 4096, nil)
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
			got := verdicts.Classify(e.evidence).Rollback
			if got.Status != test.status || !slices.Equal(got.ReasonCodes, wantReasons) {
				t.Fatalf("rollback = %s %v, want %s %v", got.Status, got.ReasonCodes, test.status, wantReasons)
			}
		})
	}
}

type rollbackReadinessRunner struct {
	inspect func() ([]byte, error)
}

func (r *rollbackReadinessRunner) Run(_ context.Context, cmd processrun.Command) processrun.Result {
	result := processrun.Result{Launched: true}
	if cmd.Args[0] == "create" {
		result.Stdout = []byte("fresh-base")
	}
	return result
}

func (r *rollbackReadinessRunner) Output(_ context.Context, _, _ string, _ ...string) ([]byte, error) {
	return r.inspect()
}
