package jinn

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bindingFixturePlan(pattern string) *PlanTree {
	return &PlanTree{Root: "find", Nodes: []PlanNode{
		{ID: "find", Commands: []PlanOp{{Tool: "find_files", Args: map[string]any{"pattern": pattern}}}, Edges: []PlanEdge{{When: Condition{Kind: "always"}, To: "read"}}},
		{ID: "read", Commands: []PlanOp{{Tool: "read_file", Args: map[string]any{"start_line": float64(1), "end_line": float64(2)}, From: &PlanResultInput{Node: "find", Path: "files", Each: true, MaxItems: 5}, Bind: map[string]string{"path": ""}}}},
	}}
}

func TestPlanBindingsFindThenRead(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	for i := 0; i < 7; i++ {
		name := fmt.Sprintf("bound-%d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\nsecond\nthird\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plan := bindingFixturePlan("bound-*.txt")
	if err := validatePlan(plan); err != nil {
		t.Fatal(err)
	}
	result, err := e.runPlanTree(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if result.StoppedReason != StopLeaf || len(result.Transcript) != 2 {
		t.Fatalf("result = %+v", result)
	}
	read := result.Transcript[1]
	if len(read.Ops) != 5 || len(read.Bindings) != 1 || read.Bindings[0].Total != 7 || !read.Bindings[0].Truncated {
		t.Fatalf("read = %+v", read)
	}
	for i, op := range read.Ops {
		if !op.OK || !strings.Contains(op.Result, fmt.Sprintf("bound-%d.txt", i)) || strings.Contains(op.Result, "third") {
			t.Fatalf("op %d = %+v", i, op)
		}
	}
	if result.executedOperations != 6 {
		t.Fatalf("operations = %d", result.executedOperations)
	}
}

func TestPlanBindingsEmptyAndUnavailable(t *testing.T) {
	t.Parallel()
	e, _ := testEngine(t)
	plan := bindingFixturePlan("absent-bound-*.txt")
	result, err := e.runPlanTree(context.Background(), plan)
	if err != nil || result.StoppedReason != StopLeaf || len(result.Transcript[1].Ops) != 0 {
		t.Fatalf("empty = %+v, %v", result, err)
	}
	// A fresh invocation cannot consume a prior invocation's results.
	plan.Root = "read"
	result, err = e.runPlanTree(context.Background(), plan)
	if err != nil || result.StoppedReason != StopError || !strings.Contains(result.Transcript[0].Ops[0].Error, "has not completed") {
		t.Fatalf("unavailable = %+v, %v", result, err)
	}
}

func TestPlanBindingsRejectAuthorityExpansion(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"run_shell", "run_plan", "write_file", "web", "change_proposal"} {
		t.Run(tool, func(t *testing.T) {
			plan := bindingFixturePlan("*.go")
			plan.Nodes[1].Commands[0].Tool = tool
			if err := validatePlan(plan); err == nil {
				t.Fatal("unsafe binding accepted")
			}
		})
	}
	plan := bindingFixturePlan("*.go")
	plan.Nodes[1].Mutates = true
	if err := validatePlan(plan); err == nil {
		t.Fatal("mutating binding accepted")
	}
	plan = bindingFixturePlan("*.go")
	plan.Nodes[1].Commands[0].Bind = map[string]string{"force": ""}
	if err := validatePlan(plan); err == nil {
		t.Fatal("force binding accepted")
	}
}

func TestPlanBindingInputValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, raw, path string
		ok              bool
	}{
		{"single", "{\"files\":[\"one.txt\"]}", "files.0", true},
		{"missing", "{\"files\":[]}", "missing", false},
		{"wrong type", "{\"files\":42}", "files", false},
		{"bad json", "text", "files", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := planBindingStore{"source": []planBindingResult{{tool: "find_files", result: PlanOpResult{OK: true, Result: tc.raw}}}}
			op := PlanOp{Tool: "read_file", From: &PlanResultInput{Node: "source", Path: tc.path}, Bind: map[string]string{"path": ""}}
			expanded, _, err := store.expand(&PlanNode{Commands: []PlanOp{op}})
			if (err == nil) != tc.ok {
				t.Fatalf("expand = %+v, %v", expanded, err)
			}
		})
	}
}

func TestPlanBindingsReferenceWindowsAndFailure(t *testing.T) {
	t.Parallel()
	store := planBindingStore{"refs": []planBindingResult{{tool: "lsp_query", result: PlanOpResult{OK: true, Result: `{"references":[{"path":"main.go","start_line":8,"end_line":20}]}`}}}}
	op := PlanOp{Tool: "read_file", From: &PlanResultInput{Node: "refs", Path: "references", Each: true}, Bind: map[string]string{"path": "path", "start_line": "start_line", "end_line": "end_line"}}
	expanded, _, err := store.expand(&PlanNode{Commands: []PlanOp{op}})
	if err != nil || len(expanded) != 1 || expanded[0].Args["path"] != "main.go" || expanded[0].Args["start_line"] != float64(8) {
		t.Fatalf("expanded = %+v, %v", expanded, err)
	}
	store["refs"][0].result.OK = false
	if _, _, err := store.expand(&PlanNode{Commands: []PlanOp{op}}); err == nil {
		t.Fatal("failed source accepted")
	}
}

func TestPlanBindingsRootingAndSharedBudget(t *testing.T) {
	t.Parallel()
	e, _ := testEngine(t)
	store := planBindingStore{"source": []planBindingResult{{tool: "find_files", result: PlanOpResult{OK: true, Result: `{"files":["../outside.txt"]}`}}}}
	op := PlanOp{Tool: "read_file", From: &PlanResultInput{Node: "source", Path: "files", Each: true}, Bind: map[string]string{"path": ""}}
	expanded, _, err := store.expand(&PlanNode{Commands: []PlanOp{op}})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := e.runPlanOp(context.Background(), e.workDir, expanded[0])
	if result.OK {
		t.Fatal("bound traversal read accepted")
	}
	ctx := &planExecutionContext{budget: &planOperationBudget{reserved: maxPlanOperations - 1}}
	if reservePlanOperations(ctx, 2) {
		t.Fatal("expanded operations escaped shared budget")
	}
}

func TestPlanBindingsCancelAndStorageBound(t *testing.T) {
	t.Parallel()
	e, _ := testEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := e.runPlanTree(ctx, bindingFixturePlan("*.txt"))
	if err != nil || result.StoppedReason != StopAborted || result.executedOperations != 0 {
		t.Fatalf("canceled = %+v, %v", result, err)
	}
	store := make(planBindingStore)
	store["find"] = make([]planBindingResult, 1)
	err = store.capture("find", 0, PlanOp{Tool: "find_files"}, PlanOpResult{OK: true, Result: "\"" + strings.Repeat("x", maxPlanTranscript+1) + "\""})
	if err == nil {
		t.Fatal("oversized binding store accepted")
	}
}

func TestPlanBindingProducerRestrictions(t *testing.T) {
	t.Parallel()
	cases := []PlanOp{
		{Tool: "lsp_query", Args: map[string]any{"queries": []any{map[string]any{"action": "references", "format": "json"}}}},
		{Tool: "project", Args: map[string]any{"action": "detect"}},
		{Tool: "lsp_query", Args: map[string]any{"action": "hover", "format": "json"}},
		{Tool: "lsp_query", Args: map[string]any{"action": "references"}},
		{Tool: "run_shell", Args: map[string]any{"command": "printf secret"}},
		{Tool: "search_files", Args: map[string]any{"pattern": "needle"}},
	}
	for _, op := range cases {
		store := make(planBindingStore)
		store["find"] = make([]planBindingResult, 1)
		if err := store.capture("find", 0, op, PlanOpResult{OK: true, Result: `{"files":["main.go"]}`, Stdout: "private stdout", Stderr: "private stderr"}); err != nil {
			t.Fatal(err)
		}
		captured := store["find"][0]
		if captured.result.Result != "" || captured.result.Stdout != "" || captured.result.Stderr != "" {
			t.Fatalf("cached prohibited output for %s", op.Tool)
		}
		if _, err := store.selectInput(&PlanResultInput{Node: "find", Path: "files"}); err == nil {
			t.Fatalf("accepted producer %s", op.Tool)
		}
	}
	op := PlanOp{Tool: "lsp_query", Args: map[string]any{"action": "references", "format": "json"}}
	store := make(planBindingStore)
	store["find"] = make([]planBindingResult, 1)
	if err := store.capture("find", 0, op, PlanOpResult{OK: true, Result: `{"references":[]}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.selectInput(&PlanResultInput{Node: "find", Path: "references"}); err != nil {
		t.Fatal(err)
	}
}

func TestPlanBindingsEmptyFanoutRouting(t *testing.T) {
	t.Parallel()
	e, _ := testEngine(t)
	plan := bindingFixturePlan("absent-bound-*.txt")
	plan.Nodes = append(plan.Nodes, PlanNode{ID: "end", Commands: []PlanOp{{Tool: "stat_file", Args: map[string]any{"path": "."}}}})
	plan.Nodes[1].Edges = []PlanEdge{{When: Condition{Kind: "exitCode", Op: "eq", Value: 0}, To: "end"}}
	result, err := e.runPlanTree(context.Background(), plan)
	if err != nil || result.StoppedReason != StopNoEdgeMatch {
		t.Fatalf("conditional empty fanout = %+v, %v", result, err)
	}
	plan.Nodes[1].Edges = append(plan.Nodes[1].Edges, PlanEdge{When: Condition{Kind: "always"}, To: "end"})
	result, err = e.runPlanTree(context.Background(), plan)
	if err != nil || result.StoppedReason != StopLeaf || len(result.PathTaken) != 3 {
		t.Fatalf("unconditional empty fanout = %+v, %v", result, err)
	}
	plan.Nodes[1].Expect = &Condition{Kind: "always"}
	result, err = e.runPlanTree(context.Background(), plan)
	if err != nil || result.StoppedReason != StopExpectFailed {
		t.Fatalf("empty fanout expect = %+v, %v", result, err)
	}
}

func TestProjectActionsPreservePlanPermissions(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"orient", "detect", "unknown"} {
		op := PlanOp{Tool: "project", Args: args("action", action)}
		want := action == "orient"
		if planPhase1ToolAllowed(op) != want || planBindingOperationAllowed(op) != want {
			t.Errorf("project %s: expected phase-one and binding eligibility %v", action, want)
		}
	}
}
