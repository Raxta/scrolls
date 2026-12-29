package domain

import (
	"testing"
)

func TestValidateDependenciesDAGValid(t *testing.T) {
	cases := []struct {
		name  string
		graph map[string][]string
	}{
		{
			name:  "empty",
			graph: nil,
		},
		{
			name: "single node without deps",
			graph: map[string][]string{
				"SCROLLS-001": {},
			},
		},
		{
			name: "linear chain",
			graph: map[string][]string{
				"SCROLLS-003": {"SCROLLS-002"},
				"SCROLLS-002": {"SCROLLS-001"},
				"SCROLLS-001": {},
			},
		},
		{
			name: "diamond DAG",
			graph: map[string][]string{
				"SCROLLS-004": {"SCROLLS-002", "SCROLLS-003"},
				"SCROLLS-003": {"SCROLLS-001"},
				"SCROLLS-002": {"SCROLLS-001"},
				"SCROLLS-001": {},
			},
		},
		{
			name: "external target not present as key",
			graph: map[string][]string{
				"SCROLLS-002": {"SCROLLS-001"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateDependenciesDAG(tc.graph); err != nil {
				t.Fatalf("expected valid DAG, got error: %v", err)
			}
		})
	}
}

func TestValidateDependenciesDAGCycles(t *testing.T) {
	cases := []struct {
		name  string
		graph map[string][]string
	}{
		{
			name: "direct self-loop",
			graph: map[string][]string{
				"SCROLLS-001": {"SCROLLS-001"},
			},
		},
		{
			name: "pairwise 2-node cycle",
			graph: map[string][]string{
				"SCROLLS-001": {"SCROLLS-002"},
				"SCROLLS-002": {"SCROLLS-001"},
			},
		},
		{
			name: "transitive 3-node cycle",
			graph: map[string][]string{
				"SCROLLS-001": {"SCROLLS-002"},
				"SCROLLS-002": {"SCROLLS-003"},
				"SCROLLS-003": {"SCROLLS-001"},
			},
		},
		{
			name: "transitive cycle with entry tail",
			graph: map[string][]string{
				"SCROLLS-001": {"SCROLLS-002"},
				"SCROLLS-002": {"SCROLLS-003"},
				"SCROLLS-003": {"SCROLLS-004"},
				"SCROLLS-004": {"SCROLLS-002"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateDependenciesDAG(tc.graph)
			assertErrorCode(t, err, ErrCodeValidationError, tc.name)
			de, _ := AsDomainError(err)
			cycle, ok := de.Details["cycle"].([]string)
			if !ok || len(cycle) < 2 || cycle[0] != cycle[len(cycle)-1] {
				t.Errorf("expected closed cycle path in details.cycle, got %v", de.Details["cycle"])
			}
		})
	}
}

func TestValidateDependencyUpdate(t *testing.T) {
	base := map[string][]string{
		"SCROLLS-001": {},
		"SCROLLS-002": {"SCROLLS-001"},
		"SCROLLS-003": {"SCROLLS-002"},
	}

	// Valid diamond addition.
	if err := ValidateDependencyUpdate(base, "SCROLLS-004", []string{"SCROLLS-002", "SCROLLS-003"}); err != nil {
		t.Fatalf("expected valid update, got %v", err)
	}

	// Direct self-loop.
	assertErrorCode(t, ValidateDependencyUpdate(base, "SCROLLS-001", []string{"SCROLLS-001"}), ErrCodeValidationError, "direct cycle")

	// Pairwise cycle: 001 -> 002 -> 001.
	assertErrorCode(t, ValidateDependencyUpdate(base, "SCROLLS-001", []string{"SCROLLS-002"}), ErrCodeValidationError, "pairwise cycle")

	// Transitive cycle: 001 -> 003 -> 002 -> 001.
	assertErrorCode(t, ValidateDependencyUpdate(base, "SCROLLS-001", []string{"SCROLLS-003"}), ErrCodeValidationError, "transitive cycle")

	// Ensure existing graph was not mutated.
	if len(base["SCROLLS-001"]) != 0 {
		t.Fatalf("existingGraph was mutated: %v", base["SCROLLS-001"])
	}
}
