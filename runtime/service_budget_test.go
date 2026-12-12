package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func blockedServiceChild() *ir.MicroCode {
	return testMicroCode([]string{"Waitable<Int>", "Int"}, []ir.Instruction{
		{Op: ir.OpZero, Payload: testTypePayload("Waitable<Int>")},
		{Op: ir.OpWaitableRecv},
		{Op: ir.OpReturn, Payload: ir.ReturnPayload{}},
	}, [][2][]uint32{{nil, {0}}, {{0}, {1}}, {nil, nil}})
}

func TestServiceBudgetReleasesScopeAdmissionAfterBackgroundWork(t *testing.T) {
	budget, err := NewServiceBudget(ServiceBudgetOptions{MaxInstances: 2, MaxBuilds: 1, MaxRequests: 1, MaxHeldResultBytes: 32})
	if err != nil {
		t.Fatal(err)
	}
	program := patchTestProgram(t, lifecycleArtifact(blockedServiceChild()), "service-admission")
	first, err := program.Instantiate(t.Context(), InstanceOptions{Budget: budget})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, first)
	second, err := program.Instantiate(t.Context(), InstanceOptions{Budget: budget})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, second)
	if _, err := program.Instantiate(t.Context(), InstanceOptions{Budget: budget}); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("instance admission: %v", err)
	}
	execution, err := first.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Start("run"); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("request admission while child still active: %v", err)
	}
	execution.Cancel()
	if _, err := execution.WaitScope(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel scope: %v", err)
	}
	if _, err := second.Call(t.Context(), "run"); err != nil {
		t.Fatal(err)
	}
	releaseBuild, err := budget.BeginBuild(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseBuild()
	if _, err := budget.BeginBuild(t.Context()); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("build admission: %v", err)
	}
	releaseResult, err := budget.ReserveResult(t.Context(), 32)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := budget.ReserveResult(t.Context(), 1); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("result admission: %v", err)
	}
	releaseBuild()
	releaseResult()
	releaseResult()
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	usage := budget.Usage()
	if usage.Instances != 1 || usage.Requests != 0 || usage.Builds != 0 || usage.HeldResultBytes != 0 ||
		usage.PeakInstances != 2 || usage.PeakRequests != 1 || usage.PeakBuilds != 1 || usage.PeakHeldResultBytes != 32 {
		t.Fatalf("usage after release: %+v", usage)
	}
}

func TestSpawnLimitPreservesOtherScopeAndAllowsRetry(t *testing.T) {
	program := patchTestProgram(t, lifecycleArtifact(blockedServiceChild()), "scope-overload")
	for _, parallelism := range []int{1, 2} {
		instance, err := program.Instantiate(t.Context(), InstanceOptions{Limits: Limits{MaxTasks: 2}, Parallelism: parallelism})
		if err != nil {
			t.Fatal(err)
		}
		cleanupTestInstance(t, instance)
		first, err := instance.Start("run")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := first.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		var limit ResourceLimitError
		if _, err := instance.Call(t.Context(), "run"); !errors.As(err, &limit) || limit.Code != "execution.task_limit" {
			t.Fatalf("spawn overload: %v", err)
		}
		stats, err := first.ScopeStats(t.Context())
		if err != nil || stats.Done || stats.Tasks != 1 || stats.Err != nil {
			t.Fatalf("other scope: %+v, %v", stats, err)
		}
		first.Cancel()
		if _, err := first.WaitScope(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := instance.Call(t.Context(), "run"); err != nil {
			t.Fatalf("retry: %v", err)
		}
	}
}

func TestScopeDeadlineSettlesBackgroundAndExemptsMain(t *testing.T) {
	artifact := lifecycleArtifact(blockedServiceChild())
	artifact.Functions[1].Code = loopingLifecycleArtifact().Functions[0].Code
	program := patchTestProgram(t, artifact, "scope-timeout")
	const duration = 100 * time.Millisecond
	instance, err := program.Instantiate(t.Context(), InstanceOptions{Limits: Limits{
		MaxScopeDuration: duration, MaxSteps: UnlimitedSteps,
	}})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	var limit ResourceLimitError
	if _, err := execution.WaitScope(ctx); !errors.As(err, &limit) || limit.Code != "execution.scope_timeout" {
		t.Fatalf("background deadline: %v", err)
	}
	if _, err := execution.Result(); err != nil {
		t.Fatalf("published result after scope deadline: %v", err)
	}
	main, err := instance.StartMain()
	if err != nil {
		t.Fatal(err)
	}
	wait, stop := context.WithTimeout(ctx, 2*duration)
	defer stop()
	if _, err := main.Wait(wait); wait.Err() != context.DeadlineExceeded || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("main ended before its caller deadline: %v (context: %v)", err, wait.Err())
	}
}
