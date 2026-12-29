package domain

import (
	"fmt"
	"sort"
	"strings"
)

type visitState uint8

const (
	visitUnvisited visitState = iota
	visitInProgress
	visitDone
)

// ValidateDependenciesDAG checks the entire dependency graph (node -> depends_on slice) for any cycles:
// direct self-loops (A -> A), pairwise cycles (A -> B -> A), and transitive cycles (A -> B -> C -> A).
// Returns a DomainError with code VALIDATION_ERROR and details["cycle"] when a cycle is detected.
func ValidateDependenciesDAG(graph map[string][]string) error {
	if len(graph) == 0 {
		return nil
	}

	nodes := make([]string, 0, len(graph))
	for node := range graph {
		nodes = append(nodes, node)
	}
	sort.Strings(nodes)

	state := make(map[string]visitState, len(graph))
	stack := make([]string, 0, len(graph))
	stackPos := make(map[string]int, len(graph))

	var dfs func(u string) []string
	dfs = func(u string) []string {
		state[u] = visitInProgress
		stackPos[u] = len(stack)
		stack = append(stack, u)

		for _, dep := range graph[u] {
			switch state[dep] {
			case visitInProgress:
				start := stackPos[dep]
				cycle := make([]string, 0, len(stack)-start+1)
				cycle = append(cycle, stack[start:]...)
				cycle = append(cycle, dep)
				return cycle
			case visitUnvisited:
				if cycle := dfs(dep); len(cycle) > 0 {
					return cycle
				}
			}
		}

		stack = stack[:len(stack)-1]
		delete(stackPos, u)
		state[u] = visitDone
		return nil
	}

	for _, node := range nodes {
		if state[node] == visitUnvisited {
			if cycle := dfs(node); len(cycle) > 0 {
				return newCycleValidationError(cycle)
			}
		}
	}
	return nil
}

// ValidateDependencyUpdate verifies that setting `node`'s depends_on list to `newDeps`
// against `existingGraph` does not introduce any direct, pairwise, or transitive cycle.
// It does not mutate existingGraph.
func ValidateDependencyUpdate(existingGraph map[string][]string, node string, newDeps []string) error {
	if node == "" {
		return NewValidationError("depends_on", "empty_node", "dependency source node must not be empty")
	}

	for _, dep := range newDeps {
		if dep == node {
			return newCycleValidationError([]string{node, node})
		}
	}

	state := make(map[string]visitState, len(existingGraph)+1)
	stack := make([]string, 0, 16)
	stackPos := make(map[string]int, 16)

	neighbors := func(u string) []string {
		if u == node {
			return newDeps
		}
		return existingGraph[u]
	}

	var dfs func(u string) []string
	dfs = func(u string) []string {
		state[u] = visitInProgress
		stackPos[u] = len(stack)
		stack = append(stack, u)

		for _, dep := range neighbors(u) {
			switch state[dep] {
			case visitInProgress:
				start := stackPos[dep]
				cycle := make([]string, 0, len(stack)-start+1)
				cycle = append(cycle, stack[start:]...)
				cycle = append(cycle, dep)
				return cycle
			case visitUnvisited:
				if cycle := dfs(dep); len(cycle) > 0 {
					return cycle
				}
			}
		}

		stack = stack[:len(stack)-1]
		delete(stackPos, u)
		state[u] = visitDone
		return nil
	}

	if cycle := dfs(node); len(cycle) > 0 {
		return newCycleValidationError(cycle)
	}
	return nil
}

func newCycleValidationError(cycle []string) *DomainError {
	err := NewValidationError(
		"depends_on",
		"dependency_cycle",
		fmt.Sprintf("dependency cycle detected: %s", strings.Join(cycle, " -> ")),
	)
	err.Details["cycle"] = cycle
	return err
}
