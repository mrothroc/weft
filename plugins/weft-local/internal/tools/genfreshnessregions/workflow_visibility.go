package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"
)

const privateRepositoryGuard = "${{ !github.event.repository.private }}"

func checkWorkflowVisibility(root string) int {
	requiredJobs := []struct{ file, job string }{
		{"ci.yml", "check"},
		{"gitleaks.yml", "scan"},
		{"release.yml", "release"},
	}
	status := 0
	for _, required := range requiredJobs {
		path := filepath.Join(root, ".github", "workflows", required.file)
		data, err := readWorkflowFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: check-workflow-visibility: cannot read %s: %v\n", path, err)
			return 2
		}
		var workflow struct {
			Jobs map[string]struct {
				If string `yaml:"if"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: check-workflow-visibility: cannot parse %s: %v\n", path, err)
			return 2
		}
		if _, ok := workflow.Jobs[required.job]; !ok {
			fmt.Fprintf(os.Stderr, "ERROR: check-workflow-visibility: %s is missing jobs.%s\n", path, required.job)
			status = 1
		}
		var jobs []string
		for job := range workflow.Jobs {
			jobs = append(jobs, job)
		}
		slices.Sort(jobs)
		for _, job := range jobs {
			if workflow.Jobs[job].If != privateRepositoryGuard {
				fmt.Fprintf(os.Stderr, "ERROR: check-workflow-visibility: %s jobs.%s.if must be %s\n", path, job, privateRepositoryGuard)
				status = 1
			}
		}
	}
	if status == 0 {
		fmt.Println("check-workflow-visibility: OK (CI, Gitleaks and release jobs require a public repository)")
	}
	return status
}
