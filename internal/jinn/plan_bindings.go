package jinn

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const maxPlanBindingItems = 20

// Bound results stay local to this invocation, independently of the display
// transcript, whose text may be truncated before the next node executes.
type planBindingResult struct {
	tool   string
	result PlanOpResult
}

type planBindingStore map[string][]planBindingResult

func planBindingSourceAllowed(tool string) bool {
	switch tool {
	case "find_files", "search_files", "list_dir", "stat_file", "project", "lsp_query":
		return true
	default:
		return false
	}
}

func planBindingOperationAllowed(op PlanOp) bool {
	if op.Shell != "" || !planBindingSourceAllowed(op.Tool) {
		return false
	}
	if op.Tool == "project" {
		return strArg(op.Args, "action") == "orient"
	}
	if op.Tool == "lsp_query" {
		return strArg(op.Args, "action") == "references" && strArg(op.Args, "format") == "json"
	}
	if op.Tool == "search_files" {
		return strArg(op.Args, "format") == "json"
	}
	return true
}

func validatePlanBindings(plan *PlanTree, node *PlanNode) error {
	for _, op := range node.Commands {
		if err := validatePlanBinding(plan, node, op); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanBinding(plan *PlanTree, node *PlanNode, op PlanOp) error {
	if op.From == nil {
		if len(op.Bind) != 0 {
			return planInvalid("node %s: bind requires from", node.ID)
		}
		return nil
	}
	if node.Mutates || op.Shell != "" || (op.Tool != "read_file" && op.Tool != "stat_file") {
		return planInvalid("node %s: result binding requires a read-only read_file or stat_file operation", node.ID)
	}
	if len(op.Bind) == 0 || op.From.Node == node.ID || op.From.Op < 0 || op.From.MaxItems < 0 || op.From.MaxItems > maxPlanBindingItems {
		return planInvalid("node %s: invalid result binding or fan-out bound (maximum %d)", node.ID, maxPlanBindingItems)
	}
	if !op.From.Each && op.From.MaxItems != 0 {
		return planInvalid("node %s: max_items requires each", node.ID)
	}
	if !planBindingHasSource(plan, op.From.Node) {
		return planInvalid("node %s: binding source must name another read-only node", node.ID)
	}
	return validatePlanBindingArguments(node.ID, op)
}

func planBindingHasSource(plan *PlanTree, id string) bool {
	for _, source := range plan.Nodes {
		if source.ID == id {
			return !source.Mutates
		}
	}
	return false
}

func validatePlanBindingArguments(nodeID string, op PlanOp) error {
	for arg, path := range op.Bind {
		lineArg := arg == "start_line" || arg == "end_line"
		if arg != "path" && (op.Tool != "read_file" || !lineArg) {
			return planInvalid("node %s: binding argument %s is not permitted", nodeID, arg)
		}
		if len(path) > 1024 {
			return planInvalid("node %s: binding path too long", nodeID)
		}
	}
	if len(op.From.Path) > 1024 {
		return planInvalid("node %s: source path too long", nodeID)
	}
	return nil
}

func planJSONPath(value any, path string) (any, error) {
	if path == "" {
		return value, nil
	}
	for _, segment := range strings.Split(path, ".") {
		switch current := value.(type) {
		case map[string]any:
			next, ok := current[segment]
			if !ok {
				return nil, fmt.Errorf("missing JSON member %q", segment)
			}
			value = next
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(current) {
				return nil, fmt.Errorf("invalid JSON index %q", segment)
			}
			value = current[index]
		default:
			return nil, fmt.Errorf("cannot select JSON member %q", segment)
		}
	}
	return value, nil
}

func (store planBindingStore) selectInput(from *PlanResultInput) (any, error) {
	results, ok := store[from.Node]
	if !ok || from.Op < 0 || from.Op >= len(results) {
		return nil, errors.New("binding source operation has not completed in this plan")
	}
	source := results[from.Op]
	if !source.result.OK || !planBindingSourceAllowed(source.tool) {
		return nil, errors.New("binding source must be a successful local structured discovery operation")
	}
	var value any
	if err := json.Unmarshal([]byte(source.result.Result), &value); err != nil {
		return nil, fmt.Errorf("binding source is not JSON: %w", err)
	}
	return planJSONPath(value, from.Path)
}

func (store planBindingStore) expand(node *PlanNode) ([]PlanOp, []PlanBindingSelection, error) {
	var commands []PlanOp
	var selections []PlanBindingSelection
	for index, op := range node.Commands {
		if op.From == nil {
			commands = append(commands, op)
			continue
		}
		value, err := store.selectInput(op.From)
		if err != nil {
			return nil, nil, fmt.Errorf("command %d: %w", index, err)
		}
		items, selection, err := planBindingItems(value, op.From, index)
		if err != nil {
			return nil, nil, err
		}
		if selection != nil {
			selections = append(selections, *selection)
		}
		for _, item := range items {
			bound, bindErr := bindPlanOperation(op, item, index)
			if bindErr != nil {
				return nil, nil, bindErr
			}
			commands = append(commands, bound)
		}
	}
	return commands, selections, nil
}

func planBindingItems(value any, from *PlanResultInput, index int) ([]any, *PlanBindingSelection, error) {
	if !from.Each {
		return []any{value}, nil, nil
	}
	items, ok := value.([]any)
	// Existing discovery tools can encode an empty slice as JSON null.
	if value == nil {
		items, ok = nil, true
	}
	if !ok {
		return nil, nil, fmt.Errorf("command %d: each requires a JSON array", index)
	}
	limit := from.MaxItems
	if limit == 0 {
		limit = maxPlanBindingItems
	}
	selected := min(limit, len(items))
	selection := &PlanBindingSelection{Command: index, Total: len(items), Selected: selected, Truncated: selected < len(items)}
	return items[:selected], selection, nil
}

func bindPlanOperation(op PlanOp, item any, index int) (PlanOp, error) {
	args := clonePlanArgs(op.Args)
	if args == nil {
		args = make(map[string]any)
	}
	for arg, path := range op.Bind {
		bound, err := planJSONPath(item, path)
		if err != nil {
			return PlanOp{}, fmt.Errorf("command %d argument %s: %w", index, arg, err)
		}
		if valueErr := validatePlanBoundValue(arg, bound, index); valueErr != nil {
			return PlanOp{}, valueErr
		}
		args[arg] = bound
	}
	return PlanOp{Tool: op.Tool, Args: args}, nil
}

func validatePlanBoundValue(arg string, bound any, index int) error {
	if arg == "path" {
		text, ok := bound.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return fmt.Errorf("command %d: path binding requires a nonempty string", index)
		}
		return nil
	}
	if number, ok := numericPlanValue(bound, true); !ok || number < 1 {
		return fmt.Errorf("command %d: line binding requires a positive integer", index)
	}
	return nil
}

// Index consumers once so ordinary tool output never enters the binding store.
func planBindingInputs(plan *PlanTree) map[string]map[int]bool {
	inputs := make(map[string]map[int]bool)
	for _, node := range plan.Nodes {
		for _, op := range node.Commands {
			if op.From == nil {
				continue
			}
			if inputs[op.From.Node] == nil {
				inputs[op.From.Node] = make(map[int]bool)
			}
			inputs[op.From.Node][op.From.Op] = true
		}
	}
	return inputs
}

func (store planBindingStore) capture(node string, index int, op PlanOp, result PlanOpResult) error {
	if !planBindingOperationAllowed(op) || !result.OK {
		return nil
	}
	remaining := maxPlanTranscript
	for _, results := range store {
		for _, stored := range results {
			remaining -= len(stored.result.Result)
		}
	}
	if len(result.Result) > remaining {
		return errors.New("structured binding results exceed the shared 200 KiB storage budget")
	}
	if !json.Valid([]byte(result.Result)) {
		return nil
	}
	store[node][index] = planBindingResult{tool: op.Tool, result: PlanOpResult{OK: true, Result: result.Result}}
	return nil
}
