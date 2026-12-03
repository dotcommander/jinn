package jinn

import (
	"context"
	"errors"
)

func (e *Engine) runPlan(ctx context.Context, args map[string]interface{}) (*ToolResult, error) {

	rawPlan, ok := args["plan"]
	if !ok {
		return nil, &ErrWithSuggestion{
			Err:        errors.New("args[\"plan\"] is required"),
			Suggestion: "provide a plan object with root and nodes",
			Code:       ErrCodeInvalidArgs,
		}
	}

	plan, err := coercePlan(rawPlan)
	if err != nil {
		return nil, err
	}

	if validationErr := validatePlan(plan); validationErr != nil {
		return nil, validationErr
	}
	if e.shellMode == ShellModeDisabled {
		for _, node := range plan.Nodes {
			for _, op := range node.Commands {
				if op.Shell != "" || op.Tool == "run_shell" {
					return nil, &ErrWithSuggestion{Err: errors.New("run_plan shell operations are disabled"), Suggestion: "restart jinn with --shell-mode=sandboxed or remove shell operations", Code: ErrCodePlanInvalid}
				}
			}
		}
	}

	result, err := e.runPlanTree(ctx, plan)
	if err != nil {
		return nil, err
	}
	result.Transcript = shapePlanTranscript(result.Transcript)
	recordPlanStats(result)

	return &ToolResult{
		Meta: map[string]any{"plan_run": result},
	}, nil
}
