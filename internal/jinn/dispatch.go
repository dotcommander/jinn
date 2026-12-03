package jinn

import (
	"context"
	"fmt"
)

// The adapters preserve each handler's natural return shape at the common
// execution boundary. Only shell execution returns separate envelope metadata.
func resultHandler(handler func(*Engine, map[string]any) (*ToolResult, error)) toolHandler {
	return func(engine *Engine, _ context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
		result, err := handler(engine, args)
		return result, nil, err
	}
}

func contextResultHandler(handler func(*Engine, context.Context, map[string]any) (*ToolResult, error)) toolHandler {
	return func(engine *Engine, ctx context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
		result, err := handler(engine, ctx, args)
		return result, nil, err
	}
}

func textHandler(handler func(*Engine, map[string]any) (string, error)) toolHandler {
	return func(engine *Engine, _ context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
		result, err := handler(engine, args)
		return textResult(result), nil, err
	}
}

func contextTextHandler(handler func(*Engine, context.Context, map[string]any) (string, error)) toolHandler {
	return func(engine *Engine, ctx context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
		result, err := handler(engine, ctx, args)
		return textResult(result), nil, err
	}
}

func shellToolHandler(engine *Engine, ctx context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
	result, meta, err := engine.runShell(ctx, args)
	return textResult(result), meta, err
}

func listToolsHandler(engine *Engine, _ context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
	return engine.dispatchListTools(args)
}

func (engine *Engine) readTool(args map[string]any) (*ToolResult, error) {
	if _, batch := args["files"]; batch {
		return engine.multiRead(args)
	}
	return engine.readFile(args)
}

func (engine *Engine) lspTool(ctx context.Context, args map[string]any) (string, error) {
	if _, batch := args["queries"]; batch {
		return engine.lspBatch(ctx, args)
	}
	return engine.lspQuery(ctx, args)
}

func (engine *Engine) projectTool(ctx context.Context, args map[string]any) (*ToolResult, error) {
	switch strArg(args, "action") {
	case "detect":
		result, err := engine.detectProject(args)
		return textResult(result), err
	case "orient":
		return engine.orientProject(ctx, args)
	default:
		return nil, &ErrWithSuggestion{
			Err:        fmt.Errorf("unknown project action: %s", strArg(args, "action")),
			Suggestion: "set action to detect or orient",
			Code:       ErrCodeInvalidArgs,
		}
	}
}
