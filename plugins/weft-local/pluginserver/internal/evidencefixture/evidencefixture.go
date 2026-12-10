// Package evidencefixture holds run-evidence fixture values shared by the
// pluginserver internal tests and its split test packages. It imports nothing
// from pluginserver, so the package's own internal tests can use it too.
package evidencefixture

// ValidRunEvidencePayload is a closed-schema no_change payload the run-evidence
// gate accepts.
const ValidRunEvidencePayload = `{"version":1,"reason":"Investigation found the existing answer correct.","checks":[{"name":"Inspect answer.txt","result":"The current answer matches the requested behavior."}]}`
