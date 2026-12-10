package plangate

import (
	"fmt"
	"slices"
	"strings"
)

func integrationUnwired(tasks []Task, edges map[string][]string, integrations []string) []Finding {
	if len(integrations) == 0 {
		return nil
	}
	var components []string
	for _, task := range tasks {
		if task.Plannable && !slices.Contains(integrations, task.ID) {
			components = append(components, task.ID)
		}
	}
	var findings []Finding
	for _, integration := range integrations {
		subjects := []string{integration}
		for _, component := range components {
			if !slices.Contains(edges[integration], component) && !slices.Contains(edges[component], integration) {
				subjects = append(subjects, component)
			}
		}
		if len(subjects) > 1 {
			findings = append(findings, newFinding(RuleIntegrationUnwired, subjects,
				fmt.Sprintf("Integration task %s is missing a direct dependency link for %s.", integration, strings.Join(subjects[1:], ", ")),
				"Add the direct dependencies in the direction the work requires, or review whether this task integrates the release."))
		}
	}
	return findings
}
